package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var taskWorkspaceTools = []string{
	"workspace_directions", "workspace_profiles", "workspace_attention_prefs",
	"workspace_hierarchy_get", "workspace_hierarchy_set", "workspace_split", "workspace_merge",
	"workspace_write_conflicts", "workspace_merge_train",
	"workspace_decision_groups", "workspace_decisions_batch", "workspace_reorganize", "workspace_retitle", "workspace_task_trace", "workspace_okr_get",
}

func TestTaskWorkspaceToolsStayDeferred(t *testing.T) {
	const retired = "workspace_repositories"
	st := &memStore{}
	if err := st.PutSetting(t.Context(), settingsKey, map[string]bool{"tasks_kernel": true}); err != nil {
		t.Fatal(err)
	}
	check := func(e *todoEnv, enabled, deferred bool) []string {
		t.Helper()
		devices := newFleetDevs()
		devices.add("macbook", "Mac")
		e.s.devs = devices
		e.f.mu.Lock()
		e.f.hello.Assistant.MachineID = "macbook"
		e.f.mu.Unlock()
		out := privacyRequest(t, e.s, "macbook", "mcp.tools", map[string]any{"assistant": true, "session_id": "owner"})
		tools, ok := out.(map[string]any)["tools"].([]proto.Tool)
		if !ok || len(tools) == 0 {
			t.Fatal("assistant discovery list is empty")
		}
		for _, name := range []string{"todo_split", "todo_merge", "repositories_list", "repository_get", "repository_add"} {
			if !slices.ContainsFunc(tools, func(tool proto.Tool) bool { return tool.Name == name }) {
				t.Errorf("Core tool %s missing from discovery", name)
			}
		}
		if slices.ContainsFunc(tools, func(tool proto.Tool) bool { return tool.Name == retired }) {
			t.Errorf("retired tool %s appears in discovery", retired)
		}
		var found, resident []string
		for _, tool := range tools {
			if slices.Contains(taskWorkspaceTools, tool.Name) {
				found = append(found, tool.Name)
				if tool.DeferLoading != deferred {
					t.Errorf("%s deferred = %v, want %v", tool.Name, tool.DeferLoading, deferred)
				}
			}
			if !tool.DeferLoading {
				resident = append(resident, tool.Name)
			}
		}
		want := taskWorkspaceTools
		if !enabled {
			want = nil
		}
		if !slices.Equal(found, want) {
			t.Errorf("workspace tools = %v, want %v", found, want)
		}
		return resident
	}
	off := taskWorkspaceEnv(t, st)
	baseline := check(off, false, true)
	for _, name := range taskWorkspaceTools {
		if _, err := off.s.runTool(t.Context(), "macbook", "owner", name, nil); err == nil || !strings.Contains(err.Error(), "unknown tool") {
			t.Errorf("module-off %s: %v", name, err)
		}
	}
	if !taskWorkspaceCompiled() {
		return
	}
	enableTaskWorkspaceConfig(t, st)
	on := taskWorkspaceEnv(t, st)
	if resident := check(on, true, true); !slices.Equal(resident, baseline) {
		t.Fatalf("enabling the module changed the resident inventory: %v -> %v", baseline, resident)
	}
	result := on.s.Tool(t.Context(), ToolCall{Name: retired, MachineID: "macbook", SessionID: "owner"})
	if !result.IsError || len(result.Content) != 1 || result.Content[0].Text != "unknown tool "+retired {
		t.Errorf("calling %s = %+v, want unknown tool", retired, result)
	}
	if err := st.PutSetting(t.Context(), settingsKey, map[string]bool{"tasks_kernel": true, "load_all_tools": true}); err != nil {
		t.Fatal(err)
	}
	check(taskWorkspaceEnv(t, st), true, false)
}

func TestTaskWorkspaceOrchestrationToolsPostgres(t *testing.T) {
	e, _ := workspaceOrchestrationPostgres(t)
	source, target := e.create("Original plan"), e.create("Revised plan")
	call := func(name, args string) []byte {
		t.Helper()
		out := repositoryAddCall(t.Context(), e.s, name, args)
		if out.IsError || len(out.Content) != 1 {
			t.Fatalf("%s: %+v", name, out)
		}
		return []byte(out.Content[0].Text)
	}
	split := pureCoreJSON[assistantwire.WorkspaceSplitResult](t,
		call("workspace_split", fmt.Sprintf(`{"id":%q,"children":[{"title":"Prepare the release"}]}`, source.ID)))
	if len(split.Children) != 1 {
		t.Fatalf("workspace_split: %+v", split)
	}
	child := split.Children[0].ID
	set := pureCoreJSON[assistantwire.WorkspaceHierarchyLink](t,
		call("workspace_hierarchy_set", fmt.Sprintf(`{"task_id":%q,"part_of":""}`, child)))
	if set.TaskID != child || set.PartOf != "" {
		t.Fatalf("workspace_hierarchy_set: %+v", set)
	}
	call("workspace_hierarchy_set", fmt.Sprintf(`{"task_id":%q,"part_of":%q}`, child, source.ID))
	childTree := pureCoreJSON[assistantwire.WorkspaceHierarchy](t,
		call("workspace_hierarchy_get", fmt.Sprintf(`{"task_id":%q}`, child)))
	if childTree.Parent == nil || childTree.Parent.ID.String() != source.ID || childTree.Parent.Title != assistantwire.TaskTitle(source.Title) {
		t.Fatalf("tool parent summary = %+v", childTree.Parent)
	}
	merge := pureCoreJSON[assistantwire.WorkspaceMergeResult](t,
		call("workspace_merge", fmt.Sprintf(`{"target_id":%q,"source_id":%q}`, target.ID, source.ID)))
	if !slices.Equal(merge.ReparentedChildren, []assistantwire.TaskID{child}) {
		t.Fatalf("workspace_merge: %+v", merge)
	}
	httpTree := e.must(http.MethodGet, taskWorkspacePrefix+"/hierarchy/"+target.ID, "").Body.String()
	toolTree := call("workspace_hierarchy_get", fmt.Sprintf(`{"task_id":%q}`, target.ID))
	if string(toolTree) != strings.TrimSpace(httpTree) {
		t.Fatalf("tool hierarchy differs from HTTP: %s, HTTP %s", toolTree, httpTree)
	}
	if got := pureCoreJSON[assistantwire.WorkspaceHierarchy](t, toolTree); len(got.ChildItems) != 1 ||
		got.ChildItems[0].ID != child || got.ChildItems[0].Title != "Prepare the release" {
		t.Fatalf("tool child summary = %+v", got.ChildItems)
	}
}

func TestTaskWorkspaceGovernanceToolsPostgres(t *testing.T) {
	e, st := workspaceOrchestrationPostgres(t)
	setSettings(t, e.s, func(v *Settings) { v.Main, v.Leaders = "c1", []string{"dir_release"} })
	task := e.create("Publish the package")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	call := func(name, args string) proto.ToolResult { return repositoryAddCall(ctx, e.s, name, args) }
	text := func(out proto.ToolResult) string {
		t.Helper()
		if out.IsError || len(out.Content) != 1 {
			t.Fatalf("tool result: %+v", out)
		}
		return out.Content[0].Text
	}
	assertDirection := func(want string) {
		t.Helper()
		row, err := st.GetTodo(ctx, task.ID)
		mustDo(t, err)
		if row.DirectionID != want {
			t.Fatalf("direction = %q, want %q", row.DirectionID, want)
		}
	}
	confirm := func(name, args string, allow bool, before func()) proto.ToolResult {
		t.Helper()
		done := make(chan proto.ToolResult, 1)
		go func() { done <- call(name, args) }()
		card, ok := awaitCard(e.s)
		if !ok || !card.OwnerProposal || card.ToolName != name || card.SessionID != "c1" || len(card.ToolInput) == 0 {
			t.Fatalf("%s did not present a request for owner confirmation: %+v", name, card)
		}
		before()
		answerCard(t, e.s, card.ID, proto.Resolution{Allow: &allow})
		select {
		case out := <-done:
			return out
		case <-ctx.Done():
			t.Fatalf("%s still waiting: %v", name, ctx.Err())
			return proto.ToolResult{}
		}
	}
	for _, read := range []struct{ tool, args, method, path string }{
		{"workspace_decision_groups", `{}`, http.MethodGet, "/decisions/groups"},
		{"workspace_task_trace", fmt.Sprintf(`{"task_id":%q}`, task.ID), http.MethodGet, "/tasks/" + task.ID + "/trace"},
		{"workspace_retitle", `{"dry_run":true}`, http.MethodPost, "/retitle?manager=assistant&dry_run=1"},
	} {
		want := e.must(read.method, taskWorkspacePrefix+read.path, "").Body.String()
		if got := text(call(read.tool, read.args)); got != strings.TrimSpace(want) {
			t.Errorf("%s = %s, HTTP = %s", read.tool, got, want)
		}
	}
	organize := fmt.Sprintf(`{"ids":[%q],"direction_id":"dir_release"}`, task.ID)
	if out := confirm("workspace_reorganize", organize, false, func() { assertDirection("") }); !out.IsError {
		t.Fatalf("declined reorganization = %+v", out)
	}
	assertDirection("")
	text(confirm("workspace_reorganize", organize, true, func() { assertDirection("") }))
	assertDirection("dir_release")
	batch := fmt.Sprintf(`{"items":[{"task_id":%q,"option":"Wait","expected_ask_id":"decision@2026-11-26T10:01:00Z","expected_asked_at":"2026-11-26T10:01:00Z"}]}`, task.ID)
	out := confirm("workspace_decisions_batch", batch, true, func() { assertDirection("dir_release") })
	receipt := pureCoreJSON[assistantwire.WorkspaceDecisionReceipt](t, []byte(text(out)))
	if receipt.Succeeded != 0 || receipt.Failed != 1 || len(receipt.Results) != 1 ||
		receipt.Results[0].Error == nil || receipt.Results[0].Error.Code != assistantwire.WorkspaceDecisionAskStale {
		t.Fatalf("workspace_decisions_batch did not use the same round checks: %+v", receipt)
	}
}

func TestTaskWorkspaceConfigToolWritesAwaitTheOwnerPostgres(t *testing.T) {
	if !taskWorkspaceCompiled() {
		t.Skip("task-workspace is excluded from this build")
	}
	st := repositorystore.New(todoTestDB(t))
	enableTaskWorkspaceConfig(t, st)
	mustDo(t, st.PutSetting(t.Context(), settings.DirectionsKey, map[string]*directionowner.Direction{"dir_release": {Name: "Release", At: time.Now()}}))
	e := taskWorkspaceEnv(t, st)
	setSettings(t, e.s, func(v *Settings) {
		v.Main = "c1"
		v.Leaders = []string{"dir_release"}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	call := func(name, args string) proto.ToolResult { return repositoryAddCall(ctx, e.s, name, args) }
	approve := func(name, args string, allow bool, before func()) proto.ToolResult {
		t.Helper()
		done := make(chan proto.ToolResult, 1)
		go func() { done <- call(name, args) }()
		card, ok := awaitCard(e.s)
		if !ok || card.ToolName != name || card.Kind != proto.IxPermission || card.SessionID != "c1" {
			t.Fatalf("%s opened unexpected confirmation: %+v", name, card)
		}
		before()
		answerCard(t, e.s, card.ID, proto.Resolution{Allow: &allow})
		select {
		case out := <-done:
			return out
		case <-ctx.Done():
			t.Fatalf("%s still waiting after owner answer: %v", name, ctx.Err())
			return proto.ToolResult{}
		}
	}
	if out := call("workspace_attention_prefs", `{"digest_window_minutes":60,"manager":"other"}`); !out.IsError || len(e.s.pendingQuestions()) != 0 {
		t.Fatalf("tool accepted a model-chosen manager: %+v", out)
	}
	out := approve("workspace_attention_prefs", `{"digest_window_minutes":60}`, true, func() {
		if got := e.s.settings(ctx).todosV2DigestWindowMinutes(); got != 0 {
			t.Fatalf("digest already changed before approval: %d", got)
		}
	})
	if out.IsError || !strings.Contains(out.Content[0].Text, `"digest_window_minutes":60`) {
		t.Fatalf("digest change: %+v", out)
	}
	if w := e.must("GET", taskWorkspacePrefix+"/attention-prefs?manager=assistant", ""); !strings.Contains(w.Body.String(), `"digest_window_minutes":60`) {
		t.Fatalf("MCP change missing from HTTP: %s", w.Body)
	}

	const profileEdit = `{"edit":{"workspace_rules":{"branch_template":"review/{task-id}"},"task_workspace_preference":"prefer-new"}}`
	for _, allowed := range []bool{false, true} {
		out := approve("workspace_profiles", profileEdit, allowed, func() {
			if cfg := e.s.settings(ctx); cfg.Workspaces.Rules().BranchTemplate != "" || workspacePreferenceOf(cfg) != preferExisting {
				t.Fatalf("profile changed before approval: %+v", cfg.Workspaces.Rules())
			}
		})
		want := ""
		if allowed {
			want = "review/{task-id}"
		}
		if got := e.s.settings(ctx).Workspaces.Rules().BranchTemplate; out.IsError || got != want {
			t.Fatalf("profile after allow=%v: got %q, want %q (%+v)", allowed, got, want, out)
		}
	}

	const notes = `{"id":"dir_release","notes":"Review the evidence."}`
	other := e.s.Tool(ctx, ToolCall{Name: "workspace_directions", MachineID: "server", SessionID: "another", Arguments: json.RawMessage(notes)})
	if !other.IsError || len(e.s.pendingQuestions()) != 0 {
		t.Fatalf("a side conversation could propose direction notes: %+v", other)
	}
	out = approve("workspace_directions", notes, true, func() {
		if got := e.s.directions().Of("dir_release"); got == nil || got.Notes != "" {
			t.Fatalf("direction notes changed before approval: %+v", got)
		}
	})
	if w := e.must("GET", taskWorkspacePrefix+"/directions/dir_release?manager=assistant", ""); out.IsError ||
		!strings.Contains(w.Body.String(), `"notes":"Review the evidence."`) {
		t.Fatalf("MCP direction notes missing from HTTP: %+v, %s", out, w.Body)
	}
}
