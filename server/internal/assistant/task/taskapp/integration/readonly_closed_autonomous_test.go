package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

const reviewTitle = "Inspect the parser"

type reviewPlanStore struct {
	*repositorystore.Store
	failAudit, failDecisions atomic.Bool
	auditWrites              atomic.Int32
	afterInsert              func()
}

func (st *reviewPlanStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == autonomy.AuditStorageKey {
		st.auditWrites.Add(1)
		if st.failAudit.Load() {
			return errors.New("audit storage unavailable")
		}
	}
	return st.Store.PutSetting(ctx, key, v)
}

func (st *reviewPlanStore) ListTodoDecisions(ctx context.Context, id string, all bool) ([]db.TodoDecisionRow, error) {
	if st.failDecisions.Load() {
		return nil, errors.New("decision read failed")
	}
	return st.Store.ListTodoDecisions(ctx, id, all)
}

func (st *reviewPlanStore) CreateTaskPlan(ctx context.Context, row db.TaskPlanRow) error {
	if err := st.Store.CreateTaskPlan(ctx, row); err != nil {
		return err
	}
	if st.afterInsert != nil {
		st.afterInsert()
	}
	return nil
}

type reviewPlanFixture struct {
	t      *testing.T
	s      *assistant.Service
	h      *readonlyFollowupHub
	st     *reviewPlanStore
	id     string
	starts int
}

func reviewTurn() proto.Item {
	return proto.Item{Role: "user", Kind: proto.KindText, Text: "Check the review status", Source: &proto.MessageSource{Kind: proto.SourceSupervision}, TS: time.Now().UTC()}
}

func interactiveTurn() proto.Item {
	return proto.Item{ID: "message", Role: "user", Kind: proto.KindText, Text: "Continue the parser work", TS: time.Now().UTC()}
}

func newReviewPlan(t *testing.T, turn proto.Item, closed bool) *reviewPlanFixture {
	t.Helper()
	_, store := openTerminalTestDB(t)
	st := &reviewPlanStore{Store: store}
	now := time.Now().UTC()
	if err := st.CreateTodo(t.Context(), db.TodoRow{ID: "parent", Title: "Deliver parser changes", Origin: "conv1", ItemType: db.ItemTypeTask, OwnerRequested: true, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	s, h := newReadonlyFollowupServiceStore(t, st)
	f := &reviewPlanFixture{t: t, s: s, h: h, st: st}
	t.Cleanup(func() { f.s.Close() })
	f.policy("autonomous")
	f.setting("tasks.trust", []string{"box|/code/app|edit"})
	h.setConvItems("conv1", turn)
	f.id, _ = startReadonlyAudit(t, s, h, reviewTitle, closed)
	f.starts = h.cleanupStarts()
	h.setConvItems("conv1", reviewTurn())
	return f
}

func (f *reviewPlanFixture) setting(key string, value any) {
	f.t.Helper()
	if err := f.st.PutSetting(f.t.Context(), key, value); err != nil {
		f.t.Fatal(err)
	}
}

func (f *reviewPlanFixture) policy(name string) {
	f.setting("assistant", map[string]any{"machine_id": "server", "main": "conv1", "orchestration_policy": name})
}

func (f *reviewPlanFixture) task() map[string]any {
	return map[string]any{
		"title": reviewTitle, "goal": "Fix the parser", "role": "worker", "machine": "box", "cwd": "/code/app",
		"workspace": "none", "permission": "bypassPermissions", "why": "The source is on this machine",
		"prompt": "Fix the parser and run its tests.", "done_when": []string{"Parser tests pass"},
		"distinct_from": []map[string]string{{"todo_id": f.id, "reason": "Separate implementation after inspection"}},
	}
}

func (f *reviewPlanFixture) plan(tasks ...map[string]any) (string, error) {
	f.t.Helper()
	return runToolJSON(f.t, f.s, "conv1", "task_plan", map[string]any{"tasks": tasks})
}

func (f *reviewPlanFixture) audits(want int) assistantwire.AutonomousAuditEntry {
	f.t.Helper()
	list, err := autonomy.NewEngine().List(f.t.Context(), f.st, autonomy.NewListFilter(50))
	if err != nil {
		f.t.Fatal(err)
	}
	var got int
	var audit assistantwire.AutonomousAuditEntry
	for _, row := range list.Entries {
		if row.BeforeSummary != "readonly_overlap_closed" {
			continue
		}
		got++
		audit = row
		plan, err := f.st.TaskPlan(f.t.Context(), row.Target)
		if err != nil || plan == nil || row.ActionKind != assistantwire.AutonomousActionTaskPlan || row.ToolName != "task_plan" ||
			!strings.Contains(row.Summary, f.id) || !strings.Contains(row.Summary, "1 task(s)") {
			f.t.Fatalf("unexpected admission %+v, plan error %v", row, err)
		}
	}
	if got != want {
		f.t.Fatalf("got %d review admissions, want %d: %+v", got, want, list.Entries)
	}
	return audit
}

func (f *reviewPlanFixture) started(task map[string]any) assistantwire.AutonomousAuditEntry {
	f.t.Helper()
	out, err := f.plan(task)
	if err != nil || !strings.Contains(out, "automatic start initiated") {
		f.t.Fatalf("expected automatic start: %v (%s)", err, out)
	}
	waitWorkspaceCond(f.t, "independent worker launch", func() bool { return f.h.cleanupStarts() == f.starts+1 })
	old, err := f.st.GetTodo(f.t.Context(), f.id)
	if err != nil || old == nil || old.DoneAt == nil {
		f.t.Fatalf("closed review changed: %v, %v", old, err)
	}
	id := staleTodoIDPattern.FindString(out)
	worker, err := f.st.GetTodo(f.t.Context(), id)
	parent, _ := task["part_of"].(string)
	if err != nil || worker == nil || worker.ID == f.id || worker.PartOf != parent || worker.PlanID == old.PlanID || !strings.Contains(out, worker.PlanID) {
		f.t.Fatalf("expected a separate plan and task: %v, %v (%s)", worker, err, out)
	}
	audit := f.audits(1)
	if audit.Target != worker.PlanID {
		f.t.Fatalf("audit target %s, started %s", audit.Target, worker.PlanID)
	}
	if got := f.st.auditWrites.Load(); got != 1 {
		f.t.Fatalf("audit writes = %d", got)
	}
	return audit
}

func (f *reviewPlanFixture) refused(tasks ...map[string]any) {
	f.t.Helper()
	out, err := f.plan(tasks...)
	if err == nil || !strings.Contains(out, f.id) || !strings.Contains(out, "irreversible") {
		f.t.Fatalf("expected closed review refusal: %v (%s)", err, out)
	}
	f.noStart()
}

func (f *reviewPlanFixture) noStart() {
	f.t.Helper()
	f.audits(0)
	if got := f.h.cleanupStarts(); got != f.starts {
		f.t.Fatalf("worker launches %d, want %d", got, f.starts)
	}
}

type reviewScratchHub struct{ *readonlyFollowupHub }

func (h reviewScratchHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == nodeproto.MethodWorkspaceScratchPrepare {
		return json.Marshal(nodeproto.ScratchWorkspaceResult{Path: "/scratch/parser"})
	}
	return h.readonlyFollowupHub.DeviceCall(ctx, p)
}

type unconfirmedBox struct{}

func (unconfirmedBox) PendingMachineIDs(context.Context) ([]string, error) {
	return []string{"box"}, nil
}

// Reload a historical brief through the same store read used after a restart.
func (f *reviewPlanFixture) restore(record, state string, trust assistant.MachineTrust) {
	f.t.Helper()
	ctx := f.t.Context()
	f.s.Close()
	if record != "" {
		if err := f.st.UnlinkTaskBriefTodo(ctx, f.id); err != nil {
			f.t.Fatal(err)
		}
		now := time.Now().UTC()
		created, err := f.st.CreateTaskBrief(ctx, db.TaskBriefRow{ID: "historical", Brief: json.RawMessage(record), State: json.RawMessage(state), CreatedAt: now, UpdatedAt: now})
		if err != nil || !created {
			f.t.Fatalf("create brief: %v, %v", created, err)
		}
		linked, err := f.st.LinkTaskBriefTodo(ctx, db.TaskBriefTodoRow{TodoID: f.id, BriefID: "historical", LinkedAt: now})
		if err != nil || !linked {
			f.t.Fatalf("link brief: %v, %v", linked, err)
		}
	}
	f.s = newService(assistant.Options{Hub: f.h, Store: func() assistant.Store { return f.st }, Trust: trust, Logf: func(string, ...any) {}})
}

func (f *reviewPlanFixture) waitsForStart(task map[string]any) {
	f.t.Helper()
	out, err := f.plan(task)
	if err != nil || !strings.Contains(out, "Start on its card") {
		f.t.Fatalf("expected a Start card: %v (%s)", err, out)
	}
	f.noStart()
}

func TestReadonlyClosedAutonomousScheduled(t *testing.T) {
	f := newReviewPlan(t, reviewTurn(), true)
	task := f.task()
	task["part_of"] = "parent"
	task["workspace"] = "new"
	f.started(task)
	f.h.wsMu.Lock()
	defer f.h.wsMu.Unlock()
	if len(f.h.physical) != 1 {
		t.Fatal("expected a newly prepared workspace")
	}
}

func TestReadonlyClosedAutonomousInteractive(t *testing.T) {
	f := newReviewPlan(t, reviewTurn(), true)
	f.h.setConvItems("conv1", interactiveTurn())
	f.started(f.task())
}

func TestReadonlyClosedAutonomousGuided(t *testing.T) {
	t.Run("independent", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		f.policy("guided")
		f.refused(f.task())
	})
	t.Run("mixed with continuation", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		open, session := startReadonlyAudit(t, f.s, f.h, "Inspect queues", false)
		if err := f.st.ReleaseTodoAgent(t.Context(), open, "box", session, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		// A stopped predecessor on the same launcher qualifies for an audited continuation.
		f.h.resumeFakeHub.mu.Lock()
		for i, row := range f.h.resumeFakeHub.sessions["box"] {
			if row.SessionID == session {
				f.h.resumeFakeHub.sessions["box"][i].Launcher = "claude"
				f.h.resumeFakeHub.sessions["box"][i].Status = proto.StatusInterrupted
			}
		}
		f.h.resumeFakeHub.mu.Unlock()
		f.restore("", "", nil)
		f.starts = f.h.cleanupStarts()
		f.policy("guided")
		f.h.setConvItems("conv1", interactiveTurn())
		next := f.task()
		delete(next, "distinct_from")
		next["title"], next["continues"], next["continues_why"] = "Implement queue fix", open, "Start implementation"
		f.refused(next, f.task())
		if f.st.auditWrites.Load() != 1 {
			t.Fatal("the continuation did not enter the audited start path")
		}
	})
}

func TestReadonlyClosedAutonomousDrift(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*reviewPlanFixture)
	}{
		{"policy", func(f *reviewPlanFixture) { f.policy("guided") }},
		{"late owner decision", func(f *reviewPlanFixture) { f.decision(f.id, db.DecisionCard) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReviewPlan(t, reviewTurn(), true)
			f.st.afterInsert = func() { tc.change(f) }
			out, err := f.plan(f.task())
			if err == nil || !strings.Contains(out, f.id) || !strings.Contains(out, "irreversible") || f.h.cleanupStarts() != f.starts {
				t.Fatalf("expected start refusal: %v (%s)", err, out)
			}
			f.audits(1)
			if f.st.auditWrites.Load() != 1 {
				t.Fatal("duplicate audit")
			}
		})
	}
}

func (f *reviewPlanFixture) decision(id, source string) {
	f.t.Helper()
	_, err := f.st.InsertTodoDecision(f.t.Context(), db.TodoDecisionRow{
		ID: "choice", TodoID: id, Source: source, Question: "Edit the parser now?", Choice: "Wait for a follow-up", CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *reviewPlanFixture) checkPlanCount(want int) {
	f.t.Helper()
	plans, err := f.st.TaskPlans(f.t.Context(), "conv1")
	if err != nil || len(plans) != want {
		f.t.Fatalf("plan count %d, want %d, err %v", len(plans), want, err)
	}
}

func TestReadonlyClosedAutonomousSources(t *testing.T) {
	for _, tc := range []struct{ name, record string }{
		{"quoted relay", `{"started_by":"leader","trigger":"conversation","request":{"text":"Read only","conversation":"main","message_id":"quote"}}`},
		{"supervision carrying a request", `{"started_by":"assistant","trigger":"supervision","request":{"text":"Inspect only"}}`},
		{"reconstructed", `{"started_by":"leader","trigger":"supervision","reconstructed":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReviewPlan(t, reviewTurn(), true)
			f.restore(tc.record, "{}", nil)
			f.refused(f.task())
		})
	}
	t.Run("owner without user_requested", func(t *testing.T) {
		f := newReviewPlan(t, interactiveTurn(), true)
		f.decision(f.id, db.DecisionAgent)
		f.refused(f.task())
	})
	t.Run("unquoted relay", func(t *testing.T) {
		turn := reviewTurn()
		turn.Source = &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "main"}
		f := newReviewPlan(t, turn, true)
		f.refused(f.task())
	})
}

func TestReadonlyClosedAutonomousDecisions(t *testing.T) {
	for _, tc := range []struct{ name, state string }{
		{"scope approval", `{"log":[{"kind":"scope","approval":{"text":"Keep it read only"}}]}`},
		{"scope decision", `{"log":[{"kind":"scope","decision_id":"choice"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReviewPlan(t, reviewTurn(), true)
			f.restore(`{"started_by":"assistant","trigger":"supervision"}`, tc.state, nil)
			f.refused(f.task())
		})
	}
	t.Run("owner declined", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		f.decision(f.id, db.DecisionCard)
		f.refused(f.task())
	})
	t.Run("agent note", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		f.decision(f.id, db.DecisionAgent)
		f.started(f.task())
	})
	t.Run("unreadable decisions", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		f.st.failDecisions.Store(true)
		f.refused(f.task())
	})
}

func TestReadonlyClosedAutonomousTrust(t *testing.T) {
	t.Run("unconfirmed machine", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		f.restore("", "", unconfirmedBox{})
		f.refused(f.task())
	})
	t.Run("revoked", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		f.setting("assistant.standing_authorizations", map[string]any{"revision": 1, "revoked_scopes": []map[string]string{{"machine_id": "box", "directory": "/code/app"}}})
		f.waitsForStart(f.task())
	})
	t.Run("blocked directory", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		task := f.task()
		task["cwd"] = "/code/app/.ssh"
		f.refused(task)
	})
	t.Run("scratch without trust", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		f.s.Close()
		f.h.resumeFakeHub.mu.Lock()
		for i := range f.h.devices {
			f.h.devices[i].ScratchWorkspace = true
		}
		f.h.resumeFakeHub.mu.Unlock()
		f.setting("tasks.trust", []string{})
		f.s = newService(assistant.Options{Hub: reviewScratchHub{f.h}, Store: func() assistant.Store { return f.st }, Logf: func(string, ...any) {}})
		task := f.task()
		task["workspace"] = "scratch"
		delete(task, "cwd")
		f.refused(task)
	})
	for _, tc := range []struct {
		name string
		keys []string
	}{
		{"bare directory", nil}, {"read only", []string{"box|/code/app|read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReviewPlan(t, reviewTurn(), true)
			f.setting("tasks.trust", tc.keys)
			f.refused(f.task())
		})
	}
}

func TestReadonlyClosedAutonomousCaller(t *testing.T) {
	t.Run("extension", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		item := reviewTurn()
		item.Source = &proto.MessageSource{Kind: proto.SourceExtension, Title: "Sample"}
		f.h.setConvItems("conv1", item)
		if err := f.s.Call(t.Context(), "server", assistantwire.DeviceAssistantSend, map[string]any{
			"session_id": "conv1", "text": item.Text, "message_source": item.Source, "client_msg_id": "extension-event",
		}, nil); err != nil {
			t.Fatal(err)
		}
		f.refused(f.task())
	})
	t.Run("unknown turn", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		f.h.setConvItems("conv1")
		f.refused(f.task())
	})
	t.Run("private space", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		f.h.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Space: "private"})
		f.waitsForStart(f.task())
	})
	t.Run("external watch wake", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		now := time.Now().UTC()
		ref := assistantwire.ExternalRef{Provider: "teamchat", Container: assistantwire.ExternalRefNode{Kind: "source", ID: "teamchat"}}
		watch, err := f.st.CreateExternalWatch(t.Context(), "example-watch", assistantwire.ExternalWatchInput{
			Title: "Parser status", ExternalRef: ref, OnMatch: assistantwire.ExternalWatchActionWake, OneShot: true, MachineID: "server", SessionID: "conv1",
		}, now)
		if err != nil {
			t.Fatal(err)
		}
		event := assistantwire.ExternalInboxEvent{Key: "example-event", EventID: "example-event", InboxID: "example-item", Ref: ref, Path: []assistantwire.ExternalRef{ref}, Summary: "Parser alert", WatchOnly: true}
		item, err := json.Marshal(assistant.InboxItem{ID: string(event.InboxID), Source: string(ref.Provider), ExternalPath: event.Path})
		if err != nil {
			t.Fatal(err)
		}
		if err = f.st.SaveExternalInboxItems(t.Context(), []db.InboxRow{{ID: string(event.InboxID), Data: item, UpdatedAt: now}}, []assistantwire.ExternalInboxEvent{event}, now); err != nil {
			t.Fatal(err)
		}
		runLoopUntil(t, f.s, "watch delivered to supervisor", func() bool {
			hit, err := f.st.HasExternalWatchHit(t.Context(), watch.ID, event.Key)
			return err == nil && hit && len(f.h.sendsTo("conv1")) > 0
		})
		f.waitsForStart(f.task())
	})
	for _, role := range []string{"supervised_task", "trusted_schedule", "owner_conversation"} {
		t.Run(role, func(t *testing.T) {
			f := newReviewPlan(t, reviewTurn(), true)
			f.setting("assistant", map[string]any{"machine_id": "server", "main": "supervisor", "orchestration_policy": "autonomous"})
			switch role {
			case "supervised_task":
				now := time.Now().UTC()
				if err := f.st.CreateTodo(t.Context(), db.TodoRow{ID: "delegation", Title: "Delegated work", Origin: "supervisor", ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now}); err != nil {
					t.Fatal(err)
				}
				if _, err := f.st.LinkTodoAgentWithSource(t.Context(), "delegation", "server", "conv1", "Worker", "/code/app", "claude", "", "plan", "", now); err != nil {
					t.Fatal(err)
				}
			case "trusted_schedule":
				f.setting("assistant.origins", map[string]any{"conv1": map[string]string{"origin": assistant.OriginTask, "machine_id": "server", "by": "start", "ref": "routine"}})
				f.setting(schedule.TasksKey, []schedule.Task{{ID: "routine", Title: "Daily report", Enabled: true, Repeat: schedule.RepeatDaily, CreatedBy: "assistant", RunMachineID: "server", RunSessionID: "conv1"}})
			case "owner_conversation":
				f.setting("assistant.origins", map[string]any{"conv1": map[string]string{"origin": assistant.OriginUser, "machine_id": "server", "by": "start"}})
			}
			f.restore("", "", nil)
			if role == "supervised_task" {
				out, err := f.plan(f.task())
				if err == nil || !strings.Contains(out, "agent handed out as a task") {
					t.Fatalf("expected worker delegation refusal: %v (%s)", err, out)
				}
				f.noStart()
				return
			}
			f.refused(f.task())
		})
	}
	t.Run("external data", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		args, err := json.Marshal(map[string]any{"tasks": []map[string]any{f.task()}})
		if err != nil {
			t.Fatal(err)
		}
		result := f.s.Tool(autonomy.WithExternalDataTurnContext(t.Context()), assistant.ToolCall{MachineID: "server", SessionID: "conv1", Name: "task_plan", Arguments: args})
		if !result.IsError || !strings.Contains(toolResultText(result), f.id) {
			t.Fatalf("external turn: %s", toolResultText(result))
		}
		f.noStart()
	})
}

func TestReadonlyClosedAutonomousIsolation(t *testing.T) {
	for _, step := range []string{"irreversible", "outward", "money"} {
		t.Run(step, func(t *testing.T) {
			f := newReviewPlan(t, reviewTurn(), true)
			task := f.task()
			task["owner_step"] = step
			if step == "irreversible" {
				f.waitsForStart(task)
			} else {
				f.refused(task)
			}
		})
	}
	t.Run("continues", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		task := f.task()
		task["continues"], task["continues_why"] = f.id, "Resume the inspection"
		delete(task, "distinct_from")
		f.waitsForStart(task)
	})
	t.Run("open review", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), false)
		out, err := f.plan(f.task())
		if err == nil || !strings.Contains(out, "continues="+f.id) {
			t.Fatalf("open review: %v (%s)", err, out)
		}
		f.noStart()
	})
	t.Run("direct launch", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		item := interactiveTurn()
		item.Text += " from " + f.id
		f.h.setConvItems("conv1", item)
		out, err := runToolJSON(t, f.s, "conv1", "agent_start", map[string]any{
			"machine": "box", "cwd": "/code/app", "prompt": "Implement the fix", "distinct_from": f.task()["distinct_from"],
		})
		if err == nil || !strings.Contains(out, f.id) {
			t.Fatalf("direct launch: %v (%s)", err, out)
		}
		f.noStart()
	})
	t.Run("pending card replacement", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		f.h.setConvItems("conv1", interactiveTurn())
		f.setting("assistant.standing_authorizations", map[string]any{"revision": 1, "revoked_scopes": []map[string]string{{"machine_id": "box", "directory": "/code/app"}}})
		// The earlier card predates discovery of the reusable review session.
		f.h.resumeFakeHub.mu.Lock()
		sessions := f.h.resumeFakeHub.sessions["box"]
		delete(f.h.resumeFakeHub.sessions, "box")
		f.h.resumeFakeHub.mu.Unlock()
		draft := f.task()
		delete(draft, "distinct_from")
		out, err := f.plan(draft)
		if err != nil || !strings.Contains(out, "Start on its card") {
			t.Fatalf("pending card: %v (%s)", err, out)
		}
		f.h.setSessions("box", sessions...)
		f.setting("assistant.standing_authorizations", map[string]any{"revision": 2})
		f.refused(f.task())
		f.checkPlanCount(2)
	})
	t.Run("hidden owner review", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		f.h.setConvItems("conv1", interactiveTurn())
		other, _ := startReadonlyAudit(t, f.s, f.h, "Check memory usage", true)
		f.starts = f.h.cleanupStarts()
		f.h.setConvItems("conv1", reviewTurn())
		task := f.task()
		task["distinct_from"] = []map[string]string{{"todo_id": f.id, "reason": "Implementation"}, {"todo_id": other, "reason": "Separate change"}}
		f.refused(task)
	})
}

func TestReadonlyClosedAutonomousAtomicity(t *testing.T) {
	t.Run("audit write failure", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		f.st.failAudit.Store(true)
		f.refused(f.task())
		if f.st.auditWrites.Load() != 1 {
			t.Fatal("missing audit attempt")
		}
		f.checkPlanCount(1)
	})
	t.Run("mixed batch", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		f.h.setConvItems("conv1", interactiveTurn())
		other, _ := startReadonlyAudit(t, f.s, f.h, "Analyze renderer", true)
		f.starts = f.h.cleanupStarts()
		f.h.setConvItems("conv1", reviewTurn())
		second := f.task()
		second["title"] = "Analyze renderer"
		second["distinct_from"] = []map[string]string{{"todo_id": other, "reason": "Separate implementation"}}
		out, err := f.plan(f.task(), second)
		if err == nil || !strings.Contains(out, other) {
			t.Fatalf("expected refusal of second task: %v (%s)", err, out)
		}
		f.noStart()
		f.checkPlanCount(2)
	})
	t.Run("two reviews one audit", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		other, _ := startReadonlyAudit(t, f.s, f.h, "Inspect another component", true)
		f.starts = f.h.cleanupStarts()
		task := f.task()
		task["distinct_from"] = []map[string]string{{"todo_id": f.id, "reason": "Implementation"}, {"todo_id": other, "reason": "Separate changes"}}
		if audit := f.started(task); !strings.Contains(audit.Summary, other) {
			t.Fatalf("second review missing from audit: %+v", audit)
		}
	})
	t.Run("no overlap", func(t *testing.T) {
		f := newReviewPlan(t, reviewTurn(), true)
		task := f.task()
		task["title"] = "Update renderer"
		out, err := f.plan(task)
		if err != nil {
			t.Fatalf("ordinary plan: %v (%s)", err, out)
		}
		waitWorkspaceCond(t, "ordinary launch", func() bool { return f.h.cleanupStarts() == f.starts+1 })
		f.audits(0)
	})
}
