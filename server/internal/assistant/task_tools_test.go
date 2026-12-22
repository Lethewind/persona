//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func attachTaskMCPNode(t *testing.T, s *Service, hub *fakeHub) {
	t.Helper()
	devs := newFleetDevs()
	node := devs.add("server", "Server")
	node.call = func(method string, params json.RawMessage) (any, error) {
		return hub.DeviceCall(t.Context(), DeviceCall{Device: "server", Method: method, Params: params})
	}
	s.devs = devs
}

func taskMCPReply[T any](t *testing.T, result proto.ToolResult) T {
	t.Helper()
	var reply T
	if result.IsError {
		t.Fatalf("MCP call failed: %s", result.Content[0].Text)
	}
	if err := json.Unmarshal([]byte(result.Content[0].Text), &reply); err != nil {
		t.Fatalf("MCP reply: %s (%v)", result.Content[0].Text, err)
	}
	return reply
}

func answerTaskMCPCard(ctx context.Context, s *Service, allow bool) <-chan error {
	answered := make(chan error, 1)
	go func() {
		q, ok := awaitCard(s)
		if !ok {
			answered <- context.DeadlineExceeded
			return
		}
		answer, err := json.Marshal(proto.Resolution{Allow: &allow})
		if err == nil {
			_, err = s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: answer})
		}
		answered <- err
	}()
	return answered
}

func TestCoreTaskMCPListMatchesTaskPages(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, database *db.DB) {
		setSettings(t, e.s, func(v *Settings) { v.TasksKernel.state = labsOff })
		attachTaskMCPNode(t, e.s, e.f)
		ctx := t.Context()
		call := func(args string) proto.ToolResult {
			t.Helper()
			return callAssistantMCP(t, ctx, e.s, "server", "owner", "task_list", args)
		}
		create := func(body string) assistantwire.TaskID {
			t.Helper()
			return decodeTaskReply[assistantwire.TaskWriteReply](t, e.must(http.MethodPost, "/api/v1/tasks", body)).Task.ID
		}
		titleMatch := create(`{"title":"Release checklist"}`)
		notesMatch := create(`{"title":"Choose a layout","notes":"Review the RELEASE draft"}`)
		create(`{"title":"Unrelated work"}`)
		closed := create(`{"title":"Published release"}`)
		e.must(http.MethodPatch, "/api/v1/todos/"+closed.String(), `{"done":true}`)

		id := notesMatch.String()
		now := e.s.todoViewNow()
		ask := &acceptAsk{Conclusion: true, Outcome: outcomeDecide, AskedAt: now, Reason: "Choose a layout"}
		if _, _, err := e.s.updateSupervision(ctx, id, func(v *Supervision) bool {
			v.State = reviewNeedsUser
			return true
		}); err != nil {
			t.Fatal(err)
		}
		if database != nil {
			storeTodoViewState(t, database, id, db.TodoStateRecord{
				Lifecycle: "open", ExecutionState: "waiting_owner", AskID: projection.DecisionAskID(now), CanWait: &ask.ForBriefing,
			})
		}
		e.s.accept.mu.Lock()
		e.s.accept.loaded = true
		e.s.accept.asks = map[string]*acceptAsk{id: ask}
		e.s.accept.mu.Unlock()

		list := func(args map[string]any) assistantwire.TaskList {
			t.Helper()
			body, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			return taskMCPReply[assistantwire.TaskList](t, call(string(body)))
		}
		counts := assistantwire.TaskListCounts{Open: 3, NeedsYou: 1, Closed: 1}
		var found []assistantwire.TaskID
		for _, tc := range []struct {
			filter, httpFilter, query string
			rows                      int
		}{
			{"", "active", "", 3},
			{"active", "active", "", 3},
			{"needs_you", "needs_you", "", 1},
			{"closed", "closed", "", 1},
			{"all", "", "", 4},
			{"", "active", " rElEaSe ", 2}, // the tool's search is the list's `q` (#24893): a title and a notes match
		} {
			args := map[string]any{"limit": 1, "query": tc.query}
			if tc.filter != "" {
				args["filter"] = tc.filter
			}
			q := url.Values{"filter": {tc.httpFilter}, "limit": {"1"}, "q": {tc.query}}
			for i := range tc.rows {
				got := list(args)
				want := decodeTaskReply[assistantwire.TaskList](t, e.must(http.MethodGet, "/api/v1/tasks?"+q.Encode(), ""))
				if len(got.Tasks) != 1 || got.Counts != counts || !reflect.DeepEqual(got, want) {
					t.Fatalf("filter %q page %d: MCP %+v, HTTP %+v, counts want %+v", tc.filter, i, got, want, counts)
				}
				if tc.query != "" {
					found = append(found, got.Tasks[0].ID)
				}
				if (got.NextCursor != "") != (i+1 < tc.rows) {
					t.Fatalf("filter %q page %d: unexpected cursor %q", tc.filter, i, got.NextCursor)
				}
				args["cursor"] = got.NextCursor
				q.Set("cursor", got.NextCursor.String())
			}
		}

		if !slices.Contains(found, titleMatch) || !slices.Contains(found, notesMatch) {
			t.Fatalf("search IDs = %v, want %s and %s", found, titleMatch, notesMatch)
		}
		if got := list(map[string]any{"filter": "needs_you", "query": "release"}); len(got.Tasks) != 1 || got.Tasks[0].ID != notesMatch {
			t.Fatalf("search restricted to needs_you: %+v", got)
		}
		if got := list(map[string]any{"query": "no matching text"}); got.Tasks == nil || len(got.Tasks) != 0 || got.NextCursor != "" || got.Counts != counts {
			t.Fatalf("empty search page: %+v", got)
		}
		for _, tc := range []struct{ args, code string }{
			{`{"filter":"working"}`, "invalid_task_filter"},
			{`{"limit":0}`, "invalid_task_limit"},
			{`{"limit":201}`, "invalid_task_limit"},
			{`{"cursor":""}`, "invalid_task_cursor"},
			{`{"cursor":"bogus!"}`, "invalid_task_cursor"},
			{`{"query":"` + strings.Repeat("x", 201) + `"}`, "invalid_task_search"},
		} {
			if got := call(tc.args); !got.IsError || !strings.Contains(got.Content[0].Text, tc.code) {
				t.Errorf("task_list %s: %+v, want %s", tc.args, got, tc.code)
			} else if tc.code == "invalid_task_filter" && !strings.Contains(got.Content[0].Text, "active, needs_you, closed or all") {
				t.Errorf("missing filter values: %s", got.Content[0].Text)
			}
		}
	})
}

func TestCoreTaskMCPWritesShareTheTodoLedger(t *testing.T) {
	e, st := topologyPostgres(t)
	setSettings(t, e.s, func(v *Settings) { v.TasksKernel.state = labsOff })
	attachTaskMCPNode(t, e.s, e.f)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	call := func(name, args string) proto.ToolResult {
		t.Helper()
		return callAssistantMCP(t, ctx, e.s, "server", "owner", name, args)
	}
	setSettings(t, e.s, func(v *Settings) { v.TodosV2 = ptr(false) })
	if refused := call("task_create", `{"title":"Piece","part_of":"todo_parent"}`); !refused.IsError || !strings.Contains(refused.Content[0].Text, "part_of") {
		t.Fatalf("flat create accepted a hierarchy request: %+v", refused)
	}
	res := call("task_create", `{"title":"Prepare a release","notes":"First draft","waiting_on":"the deploy"}`) // its reply says what the owner sees (#27352)
	created, status := taskMCPReply[assistantwire.TaskWriteReply](t, res).Task, taskMCPReply[struct{ Status string }](t, res).Status
	id := created.ID.String()
	row, err := st.GetTodo(ctx, id)
	if created.Title != "Prepare a release" || created.Manager != assistantwire.AssistantID || status != "Waiting · the deploy" || err != nil ||
		row.ItemType != db.ItemTypeTask || row.Notes != "First draft" || row.Origin != "owner" || row.WaitingKind != db.WaitingKindExternal || row.WaitingOn != "the deploy" {
		t.Fatalf("create receipt %s, stored task %+v (%v)", res.Content[0].Text, row, err)
	}
	if _, err := e.s.reusableTodo(ctx, "owner", id, false); err != nil {
		t.Fatalf("the creating chat cannot plan on the saved task: %v", err)
	}
	if p := todoNow(e.s, id).Supervision.parking(); p == nil || p.Until.IsZero() {
		t.Fatalf("task_create saved an unbounded external wait: %+v", p)
	}
	res = call("task_update", `{"id":"`+id+`","notes":"Ready to review","quiet":true,"waiting_on":""}`)
	if out := taskMCPReply[assistantwire.TaskWriteReply](t, res).Task; !out.Quiet || out.ID != created.ID || out.Notes != "Ready to review" || taskMCPReply[struct{ Status string }](t, res).Status != "Not started" {
		t.Fatalf("update receipt: %s", res.Content[0].Text)
	}
	if p := todoNow(e.s, id).Supervision.parking(); p != nil {
		t.Fatalf("task_update left a stale recheck: %+v", p)
	}
	path := "/api/v1/tasks/" + id
	get := func() taskDetailRow {
		t.Helper()
		actual := taskMCPReply[taskDetails](t, call("task_get", `{"id":"`+id+`","view":"full"}`)).Task
		httpDetail := decodeTaskReply[taskDetails](t, e.must(http.MethodGet, path, "")).Task
		if actual.ID != created.ID || actual.Notes != httpDetail.Notes || actual.Phase != httpDetail.Phase || actual.Quiet != httpDetail.Quiet {
			t.Fatalf("Core detail disagrees with MCP: %+v vs %+v", httpDetail, actual)
		}
		return actual
	}
	if result := call("task_complete", `{"id":"`+id+`"}`); result.IsError || get().Phase != assistantwire.CoreTaskPhaseDone {
		t.Fatalf("complete: %+v", result)
	}
	answered := answerTaskMCPCard(ctx, e.s, true)
	reopened := call("task_reopen", `{"id":"`+id+`"}`)
	if err := <-answered; err != nil {
		t.Fatal(err)
	}
	if reopened.IsError || !get().DoneAt.IsZero() {
		t.Fatalf("reopen: %+v", reopened)
	}
	answered = answerTaskMCPCard(ctx, e.s, true)
	deleted := call("task_delete", `{"id":"`+id+`"}`)
	if err := <-answered; err != nil {
		t.Fatal(err)
	}
	if deleted.IsError || e.do(http.MethodGet, path, "").Code != http.StatusNotFound {
		t.Fatalf("delete: %+v", deleted)
	}
}

func TestCoreTaskMCPPersistsGatesLinksDecisionsAndRuns(t *testing.T) {
	e, st := topologyPostgres(t)
	attachTaskMCPNode(t, e.s, e.f)
	enableCoreTaskReads(t, e.s)
	setSettings(t, e.s, func(v *Settings) { v.TodosV2 = ptr(false) })
	ctx := t.Context()
	task, upstream := e.create("Publish report"), e.create("Check figures")
	id := task.ID
	call := func(name, args string) proto.ToolResult {
		t.Helper()
		return callAssistantMCP(t, ctx, e.s, "server", "owner", name, `{"id":"`+id+`",`+args+`}`)
	}
	gate := taskMCPReply[assistantwire.TaskGateReply](t, call("task_gates",
		`"action":"add","kind":"todo_done","target":"`+upstream.ID+`"`)).Gate
	if gate.Target != upstream.ID || gate.State != assistantwire.TaskGateActive {
		t.Fatalf("prerequisite: %+v", gate)
	}
	if result := call("task_gates", `"action":"satisfy","gate_id":"`+gate.ID.String()+`"`); !result.IsError {
		t.Fatal("a task prerequisite was satisfied by hand")
	}
	e.must(http.MethodDelete, "/api/v1/tasks/"+upstream.ID, "")
	manual := taskMCPReply[assistantwire.TaskGateReply](t, call("task_gates", `"action":"add","kind":"manual_wait","target":"review"`)).Gate
	if result := taskMCPReply[assistantwire.TaskWriteOK](t, call("task_gates", `"action":"satisfy","gate_id":"`+manual.ID.String()+`"`)); !result.OK {
		t.Fatal("manual gate was not satisfied")
	}

	link := taskMCPReply[assistantwire.TaskLinkReply](t, call("task_links",
		`"action":"add","link":{"kind":"reference_doc","external_ref":"guide","role":"reference","url":"https://example.com/guide"}`)).Link
	persisted, err := st.TaskLinks().GetLink(ctx, string(link.ID))
	if err != nil || persisted.TaskID != id || persisted.ExternalRef != "guide" || persisted.Role != db.TaskLinkReference() {
		t.Fatalf("stored reference: %+v (%v)", persisted, err)
	}
	if result := call("task_links", `"action":"add","link":{"kind":"`+personalTodoLinkKind+`","external_ref":"unrelated"}`); !result.IsError {
		t.Fatal("generic link created a personal delegation")
	}
	updated := taskMCPReply[assistantwire.TaskLinkReply](t, call("task_links",
		`"action":"update","link":{"id":"`+string(link.ID)+`","role":"context","label":"Background"}`)).Link
	links := decodeTaskReply[assistantwire.TaskLinksReply](t, e.must(http.MethodGet, "/api/v1/tasks/"+id+"/links", ""))
	if len(links.Links) != 1 || links.Links[0].ID != updated.ID || links.Links[0].Label != "Background" {
		t.Fatalf("HTTP links after MCP update: %+v", links)
	}
	listed := taskMCPReply[assistantwire.TaskLinksReply](t, call("task_links", `"action":"list"`))
	if len(listed.Links) != 1 || listed.Links[0].Role != assistantwire.TaskLinkRoleContext {
		t.Fatalf("MCP links: %+v", listed)
	}
	if result := taskMCPReply[assistantwire.TaskWriteOK](t, call("task_links", `"action":"remove","link":{"id":"`+string(link.ID)+`"}`)); !result.OK {
		t.Fatal("link was not removed")
	}
	if links, err := st.TaskLinks().ListForTask(ctx, id, nil); err != nil || len(links) != 0 {
		t.Fatalf("link survived removal: %+v (%v)", links, err)
	}

	gates := taskMCPReply[assistantwire.TaskGatesReply](t, call("task_gates", `"action":"list"`)).Gates
	if len(gates) != 2 {
		t.Fatalf("persisted gates: %+v", gates)
	}
	for _, read := range gates {
		switch read.ID {
		case gate.ID:
			if read.State != assistantwire.TaskGateActive {
				t.Fatalf("deletion and reference links must leave the prerequisite blocked: %+v", read)
			}
		case manual.ID:
			if read.State != assistantwire.TaskGateSatisfied {
				t.Fatalf("manual check did not settle: %+v", read)
			}
		default:
			t.Fatalf("unexpected gate: %+v", read)
		}
	}
	if result := taskMCPReply[assistantwire.TaskWriteOK](t, call("task_gates", `"action":"remove","gate_id":"`+gate.ID.String()+`"`)); !result.OK {
		t.Fatal("prerequisite was not removed")
	}

	decision := taskMCPReply[struct {
		Decision db.TodoDecisionRow `json:"decision"`
		Inserted bool               `json:"inserted"`
	}](t, call("task_decisions", `"action":"record","question":"Which report?","choice":"Summary"`))
	rows, err := st.ListTodoDecisions(ctx, id, false)
	if err != nil || !decision.Inserted || len(rows) != 1 || rows[0].ID != decision.Decision.ID ||
		rows[0].Source != db.DecisionOutcome || rows[0].SourceSession != "owner" {
		t.Fatalf("stored outcome: %+v (%v)", rows, err)
	}
	read := taskMCPReply[struct {
		Decisions []db.TodoDecisionRow `json:"decisions"`
	}](t, call("task_decisions", `"action":"list"`))
	if len(read.Decisions) != 1 || read.Decisions[0].ID != decision.Decision.ID {
		t.Fatalf("MCP decisions: %+v", read)
	}

	run := taskMCPReply[assistantwire.TaskExternalRunReply](t, call("task_external_run",
		`"action":"link","run":{"source":"runner","run_id":"job-1","status":"running","updated_at":"2026-01-02T03:04:05Z"}`))
	if !run.Changed || run.Task.ExternalRun == nil || run.Task.ExternalRun.RunID != "job-1" {
		t.Fatalf("run binding: %+v", run)
	}
	observed := `"action":"update","run":{"source":"runner","run_id":"job-1","status":"waiting","updated_at":"2026-01-02T03:04:06Z"}`
	first := taskMCPReply[assistantwire.TaskExternalRunReply](t, call("task_external_run", observed))
	replay := taskMCPReply[assistantwire.TaskExternalRunReply](t, call("task_external_run", observed))
	row, err := st.GetTodo(ctx, id)
	if err != nil || !first.Changed || replay.Changed || row.ExternalRun == nil || row.ExternalRun.Status != assistantwire.TodoExternalRunStatusWaiting {
		t.Fatalf("stored observation or replay: %+v, %+v, stored %+v (%v)", first, replay, row.ExternalRun, err)
	}
	answered := answerTaskMCPCard(ctx, e.s, false)
	completion := callAssistantMCP(t, ctx, e.s, "server", "owner", "task_complete", `{"id":"`+id+`"}`)
	if err := <-answered; err != nil {
		t.Fatal(err)
	}
	if completion.IsError || e.get(id).DoneAt != nil {
		t.Fatalf("an active external run closed without confirmation: %+v", completion)
	}
	unlinked := taskMCPReply[assistantwire.TaskExternalRunReply](t, call("task_external_run", `"action":"unlink"`))
	if !unlinked.Changed || unlinked.Task.ExternalRun != nil || unlinked.Task.ID.String() != id {
		t.Fatalf("unlink changed task identity or kept the run: %+v", unlinked)
	}
}
