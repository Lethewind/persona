//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A new terminal tab could not run the file that starts the launcher (#10365).
func terminalPathRefusal(launcher, missing string) *rpc.Error {
	data, _ := json.Marshal(map[string]string{"delivered": "none", "launcher": launcher, "missing": missing, "kind": "no_such_file",
		"where": "terminal", "pane_shell": "bash"})
	return &rpc.Error{Code: proto.CodeLauncherMissing, Message: "the new tab's shell (bash) can't run " + missing, Data: data}
}

func TestFailedPlanTaskCarriesRetryWith(t *testing.T) {
	denied := &rpc.Error{Code: proto.CodeDirectoryUnavailable, Message: "cannot access start directory",
		Data: json.RawMessage(`{"delivered":"none","directory":"/code/app","retryable":false}`)}
	for _, tc := range []struct {
		failure      error
		folderCode   string
		alternatives []string
	}{
		{terminalRefusal(proto.CodeLauncherMissing, "work"), "", []string{"claude", "work2"}},
		{errors.New("the disk is full"), "", nil},
		{errors.New("directory /code/app does not exist"), proto.CodeDirectoryMissing, nil},
		{denied, proto.CodeDirectoryUnavailable, nil},
	} {
		s, f := launcherRetryHub(t)
		todo, p := failOnWork(t, s, f, tc.failure)
		if got := p.Tasks[0].RetryWith; !slices.Equal(got, tc.alternatives) {
			t.Errorf("%v suggests %v, want %v", tc.failure, got, tc.alternatives)
		}
		if tc.folderCode != "" {
			status, body := serveJSON(t, s, "GET", "/api/v1/tasks/"+todo.ID, "en", "")
			row, _ := body["task"].(map[string]any)
			failure, _ := row["start_failure"].(map[string]any)
			if status != 200 || p.Tasks[0].ErrorCode != tc.folderCode || failure["code"] != tc.folderCode || failure["machine"] != "box" || failure["retry"] != false || strings.HasPrefix(todo.StartError, "directory ") {
				t.Errorf("%s: %d %q %v", tc.folderCode, status, todo.StartError, failure)
			}
		}
	}
}

func TestReadOnlyStartRefusalOffersRetryToSupervisor(t *testing.T) {
	s, f := launcherRetryHub(t)
	f.mu.Lock()
	f.launcherList = []proto.Launcher{{Name: "work", Agent: "codex"}, {Name: "codex", Agent: "codex"}}
	f.known["conv1"] = true
	f.mu.Unlock()
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	superviseTimed(t, s, shortSuperviseTimings)
	todo, p := failOnWork(t, s, f, &rpc.Error{
		Code: "readonly_unsupported", Message: "the launcher's arguments conflict with read-only mode",
		Data: json.RawMessage(`{"delivered":"none","launchers":"codex"}`),
	})
	if got := p.Tasks[0].RetryWith; !slices.Equal(got, []string{"codex"}) {
		t.Fatalf("retry_with = %v, want [codex]", got)
	}
	ctx := t.Context()
	target, _ := json.Marshal(map[string]string{"id": todo.ID})
	result, err := s.toolTaskGet(ctx, "", target)
	if err != nil || !strings.Contains(result, `"retry_with":["codex"]`) {
		t.Fatalf("task_get = %s, %v", result, err)
	}
	items, _, err := s.feed(ctx, "conv1", time.Time{})
	if err != nil || !slices.ContainsFunc(items, func(item FeedItem) bool {
		var receipt receiptBody
		return item.Ref == todo.ID && item.Kind == feedReceipt && json.Unmarshal(item.Body, &receipt) == nil &&
			slices.Equal(receipt.RetryWith, []string{"codex"})
	}) {
		t.Fatalf("failed-start receipt lacks retry alternatives: %v", err)
	}
	waitFor(t, "supervision to offer the compatible launcher", func() bool {
		got := supervisionTo(f, "conv1", sigFailed)
		return len(got) == 1 && strings.Contains(got[0], "可换启动器：codex")
	})
	retry, _ := json.Marshal(map[string]string{
		"todo_id": todo.ID, "launcher": "codex", "reason": "Use the compatible read-only launcher.",
	})
	if _, err := s.toolTaskRetry(ctx, "conv1", retry); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the retried Agent to start", func() bool { return len(todoNow(s, todo.ID).Agents) == 1 })
	f.mu.Lock()
	last := f.starts[len(f.starts)-1]
	f.mu.Unlock()
	if last["launcher"] != "codex" || last["permission_mode"] != "plan" {
		t.Fatalf("retry must keep the read-only sandbox: %v", last)
	}
}

// Retry with another launcher: checked, then the same to-do is reopened and its agent starts on that launcher with its
// default model, in the same directory; the plan task names it and says why (in the owner's language, as the plan's
// other notes), and the task's history records the move.
// The HTTP route takes the body; one with none retries the launcher the plan has.
func TestTaskRetryWithLauncherOverride(t *testing.T) {
	s, f := launcherRetryHub(t)
	todo, _ := failOnWork(t, s, f, terminalRefusal(proto.CodeLauncherMissing, "work"))
	status, body := serveJSON(t, s, "POST", "/api/v1/todos/"+todo.ID+"/retry", "en", `{"launcher":"claude"}`)
	if status != 200 || body["todo"] == nil {
		t.Fatalf("retry: %d %v", status, body)
	}
	waitFor(t, "the agent to start on claude", func() bool { return len(onlyTodo(s).Agents) == 1 })
	f.mu.Lock()
	starts := slices.Clone(f.starts)
	f.mu.Unlock()
	if len(starts) != 2 {
		t.Fatalf("%d starts", len(starts))
	}
	if second := starts[1]; second["launcher"] != "claude" || second["model"] != nil && second["model"] != "" || second["cwd"] != starts[0]["cwd"] {
		t.Fatalf("second start %v (first %v)", second, starts[0])
	}
	if got := onlyTodo(s); got.ID != todo.ID || got.DoneAt != nil || got.StartError != "" || todoCount(s) != 1 {
		t.Fatalf("not the same to-do, reopened: %+v", got)
	}
	_, p, i, err := s.remedyOf(context.Background(), todo.ID)
	if err != nil {
		t.Fatal(err)
	}
	pt := p.Tasks[i]
	if pt.Launcher != "claude" || pt.Model != "" || pt.Tier != "" || len(pt.RetryWith) != 0 || pt.Error != "" ||
		!strings.Contains(pt.Why, "改用 claude 重新开始：work 在 box 上没开起来") {
		t.Fatalf("plan task %+v", pt)
	}
	items, _, _ := s.feed(context.Background(), "conv1", time.Time{})
	moved := slices.ContainsFunc(items, func(it FeedItem) bool {
		var b startRemedyBody
		_ = json.Unmarshal(it.Body, &b)
		return it.Kind == feedStartRemedy && b.By == "user" && b.LauncherFrom == "work" && b.LauncherTo == "claude"
	})
	if !moved {
		t.Fatalf("the move is not in the task's history: %s", feedKinds(s, "conv1"))
	}
}

// A launcher the computer does not have, one its health record says cannot run there now, or a model with no launcher
// is refused before anything changes: the to-do stays a failed start and nothing starts.
func TestTaskRetryLauncherOverrideRefusesUnknownOrUnusable(t *testing.T) {
	s, f := launcherRetryHub(t)
	todo, _ := failOnWork(t, s, f, terminalRefusal(proto.CodeLauncherMissing, "work"))
	ctx := context.Background()
	f.mu.Lock()
	f.checks["box/work2"] = proto.LauncherCheck{Agent: "claude", Error: "API Error: 401 invalid x-api-key"}
	f.mu.Unlock()
	s.models().RecordHealth(ctx, "box", "work2", models.HealthResult{Err: "API Error: 401 invalid x-api-key", Source: models.HealthSourceCheck})
	for _, c := range []struct {
		name   string
		body   string
		status int
		want   string
	}{
		{"not on the computer", `{"launcher":"nope"}`, 409, "Launchers that computer has: claude, work"},
		{"unusable there", `{"launcher":"work2"}`, 409, "work2 can’t start on box right now"},
		{"a model alone", `{"model":"glm-4.6"}`, 400, "name the launcher too"},
		{"not a model id", `{"launcher":"claude","model":"a model"}`, 400, "model"},
	} {
		status, body := serveJSON(t, s, "POST", "/api/v1/todos/"+todo.ID+"/retry", "en", c.body)
		if text, _ := body["error"].(string); status != c.status || !strings.Contains(text, c.want) {
			t.Errorf("%s: %d %v, want %d with %q", c.name, status, body, c.status, c.want)
		}
	}
	if got := onlyTodo(s); got.DoneAt == nil || got.StartError == "" {
		t.Fatalf("a refused retry changed the to-do: %+v", got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.starts) != 1 {
		t.Fatalf("%d starts after refusals", len(f.starts))
	}
}

// While the terminal could not run personad itself, every Persona-managed launcher would fail the same way: retrying
// on one is refused, and none is suggested; the computer's own launchers are still taken.
func TestTaskRetrySuggestsNoManagedLauncherWhenPersonadMissing(t *testing.T) {
	s, f := launcherRetryHub(t)
	ctx := models.WithManagedSnapshot(context.Background(), []models.StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Name: "gw-a", Kind: "api", BaseURL: "https://gateway.example.com", Model: "m"}},
		{ManagedLauncher: proto.ManagedLauncher{Name: "gw-b", Kind: "api", BaseURL: "https://gateway.example.com", Model: "m"}},
	})
	m := Device{ID: "box", Name: "box", Reachable: true, ClaudeVersion: "2.1.300"}
	failed := PlanTask{Machine: "box", Cwd: "/code/app", Launcher: "gw-a", Model: "m", TodoID: "todo_x",
		ErrorCode: proto.CodeLauncherMissing, ErrorArgs: map[string]string{"launcher": "gw-a", "missing": "/opt/persona/bin/personad",
			"kind": "no_such_file", "where": "terminal"}}
	if !s.personadMissing(ctx, failed) {
		t.Fatal("personad missing not seen")
	}
	if got := s.retryLaunchers(ctx, m, failed, terminalPathRefusal("gw-a", "/opt/persona/bin/personad")); slices.Contains(got, "gw-b") ||
		!slices.Contains(got, "claude") {
		t.Fatalf("suggested %v", got)
	}
	// Asked for by name, a managed one is still taken: the terminal may have been fixed since that record.
	task := failed
	if err := s.retryOn(ctx, &task, m, retryWith{launcher: "gw-b"}); err != nil || task.Launcher != "gw-b" {
		t.Fatalf("a managed launcher asked for by name refused: %v, task %+v", err, task)
	}
	task = failed
	if err := s.retryOn(ctx, &task, m, retryWith{launcher: "claude"}); err != nil {
		t.Fatal(err)
	}
	if task.Launcher != "claude" || task.Model != "" || task.Permission != "bypassPermissions" {
		t.Fatalf("task %+v", task)
	}
	// Another failure of a managed launcher (its key) does not rule the others out.
	other := failed
	other.ErrorArgs = map[string]string{"launcher": "gw-a", "missing": "gw-a", "kind": "not_found", "where": "terminal"}
	if s.personadMissing(ctx, other) {
		t.Fatal("a launcher missing from the shell read as personad missing")
	}
	_ = f
}

// task_retry with launcher does the same for the main conversation: a start that failed for good starts again on that
// launcher, counted as a retry, and its answer says so.
func TestToolTaskRetryWithLauncher(t *testing.T) {
	s, f := launcherRetryHub(t)
	setSettings(t, s, func(v *Settings) { v.Main = "conv1"; v.MachineID = "server" })
	todo, _ := failOnWork(t, s, f, terminalRefusal(proto.CodeLauncherMissing, "work"))
	args, _ := json.Marshal(map[string]any{"todo_id": todo.ID, "reason": "work cannot start in this terminal", "launcher": "claude"})
	res, err := s.toolTaskRetry(context.Background(), "conv1", args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res, "with launcher claude") || !strings.Contains(res, "retry 1 of 3") {
		t.Fatalf("answer %q", res)
	}
	waitFor(t, "the agent to start on claude", func() bool { return len(onlyTodo(s).Agents) == 1 })
	f.mu.Lock()
	defer f.mu.Unlock()
	if last := f.starts[len(f.starts)-1]; last["launcher"] != "claude" {
		t.Fatalf("started %v", last)
	}
}

func TestRetryOnSwitchClearsStaleLauncherChoices(t *testing.T) {
	s, _ := launcherRetryHub(t)
	m := Device{ID: "box", Name: "box", Reachable: true, ClaudeVersion: "2.1.300"}
	stale := func() PlanTask {
		return PlanTask{Machine: "box", Cwd: "/code/app", Launcher: "agy", Model: "gemini-4-neon-xhigh", Effort: "xhigh", Speed: "fast", Runtime: "agy", Channel: "native", Host: "agy", TodoID: "todo_x", Resolved: &assistantwire.ResolvedLaunchWire{Runtime: "agy", Effort: "xhigh"}}
	}
	t.Run("switch drops the old engine binding", func(t *testing.T) {
		task := stale()
		if err := s.retryOn(context.Background(), &task, m, retryWith{launcher: "claude"}); err != nil {
			t.Fatal(err)
		}
		if task.Effort != "" || task.Speed != "" || task.Runtime != "" || task.Channel != "" || task.Host != "" || task.Resolved != nil {
			t.Fatalf("a launcher switch kept the stale binding: %+v", task)
		}
		if task.Launcher != "claude" || task.Model != "" || task.Tier != "" || !task.LauncherDefaultModel {
			t.Fatalf("the switch did not pin the replacement default: %+v", task)
		}
	})
	t.Run("same launcher keeps the choices", func(t *testing.T) {
		task := stale()
		task.Model = ""
		if err := s.retryOn(context.Background(), &task, m, retryWith{launcher: "agy"}); err != nil {
			t.Fatal(err)
		}
		if task.Effort != "xhigh" || task.Speed != "fast" || task.Runtime != "agy" || task.Host != "agy" || task.Resolved == nil {
			t.Fatalf("a same-launcher retry must keep the choices: %+v", task)
		}
		task.ErrorArgs = map[string]string{"launcher": "work"}
		if err := s.retryOn(context.Background(), &task, m, retryWith{launcher: "agy"}); err != nil || task.Effort != "" || task.Resolved != nil {
			t.Fatalf("early return kept the snapshot after an implicit switch: %v %+v", err, task)
		}
	})
}

// The retry's actual session.start must omit the old effort/host so the replacement launcher starts by default.
func TestTaskRetrySwitchStartOmitsStaleEffortAndHost(t *testing.T) {
	s, f := launcherRetryHub(t)
	f.mu.Lock()
	f.launcherList = []proto.Launcher{
		{Name: "agy", Agent: "agy"},
		{Name: "claude-kuka", Agent: "claude"},
	}
	f.mu.Unlock()
	f.setFailStart(terminalRefusal(proto.CodeLauncherMissing, "agy"))
	task := map[string]any{"title": "Inspect", "prompt": "Inspect the logs", "machine": "box", "cwd": "/code/app",
		"launcher": "agy", "model": "gemini-4-neon-xhigh", "effort": "xhigh", "host": "agy",
		"readonly": false, "permission": "bypassPermissions"}
	args, _ := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
	res, err := s.toolTaskPlan(context.Background(), "conv1", args)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.startPlan(ownerStart(context.Background()), planID(t, res), nil, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the agy start to fail", func() bool { return onlyTodo(s).StartError != "" && s.taskStarting.Load() == 0 })
	f.setFailStart(nil)
	todo := onlyTodo(s)
	status, body := serveJSON(t, s, "POST", "/api/v1/todos/"+todo.ID+"/retry", "en", `{"launcher":"claude-kuka"}`)
	if status != 200 {
		t.Fatalf("retry status %d: %v", status, body)
	}
	waitFor(t, "the replacement start", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.starts) >= 2 })
	f.mu.Lock()
	last := f.starts[len(f.starts)-1]
	f.mu.Unlock()
	if last["launcher"] != "claude-kuka" {
		t.Fatalf("retry started %v", last)
	}
	if e, ok := last["effort"].(string); ok && e != "" {
		t.Fatalf("the old effort reached the replacement start: %q", e)
	}
	if h, ok := last["host"].(string); ok && h != "" {
		t.Fatalf("the agy companion host reached the claude start: %q", h)
	}
}

// A Retry of a start whose shell stopped on a question goes back to the tab its computer still keeps (in_pane), so an
// answer given there is not lost to a new tab that asks again; once the tab is no longer kept, a new tab.
func TestRetryTaskReusesTheKeptTab(t *testing.T) {
	for _, c := range []struct {
		name  string
		until time.Duration
		pane  any
	}{
		{"kept", time.Minute, "p7"},
		{"expired", -time.Minute, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, f := launcherRetryHub(t)
			data, _ := json.Marshal(map[string]string{"delivered": "none", "pane": "p7", "line": "Would you like to update? [Y/n]",
				"kept_until": time.Now().Add(c.until).UTC().Format(time.RFC3339)})
			todo, _ := failOnWork(t, s, f, &rpc.Error{Code: proto.CodeShellWaiting, Message: "shell waits", Data: data})
			if _, err := s.retryTask(context.Background(), todo.ID); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the agent to start", func() bool { return len(onlyTodo(s).Agents) == 1 })
			f.mu.Lock()
			defer f.mu.Unlock()
			if got := f.starts[len(f.starts)-1]["in_pane"]; got != c.pane {
				t.Fatalf("in_pane %v, want %v", got, c.pane)
			}
		})
	}
}
