package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/mcpdiscovery/mcpdiscoverytest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

type directionStore struct {
	*memTodoStore
	// Only the read side of the repository store should be called.
	repositoryWrites
}

type repositoryWrites interface {
	CreateTodoWithRepositories(context.Context, db.TodoRow, repositorywire.CreateBindings) error
	SetTodoRepositories(context.Context, string, repositorywire.SetInput) (repositorywire.TaskSet, error)
	SetTodoRepositoryLinks(context.Context, string, string, repositorywire.LinksInput) (repositorywire.TaskSet, error)
}

func (*directionStore) FeedConversations(context.Context, []string, []string) (map[string][]string, error) {
	return nil, nil
}

// Only the stored space distinguishes these offline directions. An empty
// value identifies the default space, while a missing key is unknown.
func (*directionStore) ConversationSpaces(_ context.Context, ids []string) (map[string]string, error) {
	spaces := map[string]string{}
	for _, id := range ids {
		switch id {
		case "past-public":
			spaces[id] = ""
		case "past-private":
			spaces[id] = "private-vault"
		}
	}
	return spaces, nil
}

const directionPR = "https://github.com/example/project/pull/7"

func (*directionStore) TodoRepositories(_ context.Context, id string) (repositorywire.TaskSet, error) {
	return repositorywire.TaskSet{TodoID: id, Repositories: []repositorywire.TaskRepository{{
		RepoID: "project", SourceSnapshot: repositorywire.SourceSnapshot{Identity: repositorywire.Identity{Provider: "github", Path: "example/project"}},
		Links: []repositorywire.TaskLink{{Kind: "pull_request", Number: "7", CanonicalURL: directionPR}, {Kind: "issue", Number: "3", CanonicalURL: "https://github.com/example/project/issues/3"}},
	}}}, nil
}

func TestDirectionGet(t *testing.T) {
	ctx := t.Context()
	st := &directionStore{memTodoStore: newMemTodoStore()}
	seedProfileRaw(t, st, "main-0001", []string{"dir-a", "dir-b", "dir-private"})
	now := time.Now().UTC()
	ended := map[string]any{"name": "Past", "by": "user", "machine_id": "mac", "at": now, "ended_at": now}
	g.Put(t, st, settings.DirectionsKey, map[string]any{
		"past-public": ended, "past-private": ended, "past-unknown": ended,
		"dir-a":     map[string]any{"name": "Release", "by": "user", "project": "project", "notes": "Check devices", "auto_review_policy": "on_demand", "machine_id": "mac", "at": now},
		"dir-ended": map[string]any{"name": "Previous", "by": "user", "machine_id": "mac", "at": now, "ended_at": now},
	})
	origin := map[string]any{"origin": "spawned", "ref": "dir-a", "machine_id": "mac", "at": now}
	g.Put(t, st, "assistant.origins", map[string]any{"opened": origin, "private-child": origin})
	st.todos["todo_private"] = db.TodoRow{ID: "todo_private", Title: "Private", Origin: "dir-private", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now}
	st.todos["todo_active"] = db.TodoRow{ID: "todo_active", Title: "Ship it", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: now}
	st.todos["todo_other"] = db.TodoRow{ID: "todo_other", Title: "Other work", Origin: "dir-b", DirectionID: "dir-b", DirectionStored: true, CreatedAt: now}
	st.todos["todo_done"] = db.TodoRow{ID: "todo_done", Title: "Closed", Origin: "dir-a", DoneAt: &now, CreatedAt: now}
	g.Put(t, st, db.TodoStagesKey, map[string]any{"todo_active": map[string]any{"phase": "working", "pr": directionPR, "pr_status": map[string]string{"url": directionPR, "state": "open"}}})
	g.Put(t, st, schedule.TasksKey, []schedule.Task{
		{ID: "daily", SessionID: "dir-a", Title: "Verify", Repeat: schedule.RepeatDaily, Time: "10:00", Enabled: true},
		{ID: "paused", SessionID: "dir-a", Title: "Publish", Repeat: schedule.RepeatDaily, Time: "11:00"},
		{ID: "elsewhere", SessionID: "dir-b", Title: "Unrelated", Repeat: schedule.RepeatDaily, Time: "12:00"},
		{ID: "hidden", SessionID: "dir-a", Space: "private-vault", Title: "Secret", Repeat: schedule.RepeatDaily, Time: "13:00"},
	})
	private := idleAssistant("dir-private")
	private.Space = "private-vault"
	child := idleAssistant("private-child")
	child.Space = private.Space
	svc, _ := newHandoffService(t, st, idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("dir-b"),
		idleAssistant("dir-ended"), private, child, idleAssistant("ordinary"), idleAssistant("opened"), codingAgent("filed", proto.StatusIdle))
	for _, caller := range []string{"main-0001", "dir-a"} {
		list := mcpdiscoverytest.Success(t, mcpdiscoverytest.Request(t, ctx, svc.NodeRequest, "mac", `{"assistant":true,"session_id":"`+caller+`"}`))
		if !list.Folding || !slices.ContainsFunc(list.Tools, func(tool proto.Tool) bool { return tool.Name == "direction_get" && tool.DeferLoading }) {
			t.Fatalf("direction_get missing from %s folded tools (folding=%t)", caller, list.Folding)
		}
	}
	reply, ok, err := svc.NodeRequest(ctx, "mac", "direction.file", json.RawMessage(`{"session_id":"filed","direction":"dir-a"}`))
	if err != nil || !ok {
		t.Fatal(reply, err)
	}
	call := func(caller, args string, denied bool) string {
		t.Helper()
		res := svc.Tool(ctx, assistant.ToolCall{MachineID: "mac", SessionID: caller, Name: "direction_get", Arguments: json.RawMessage(args)})
		if res.IsError != denied || len(res.Content) != 1 {
			t.Fatalf("%s %s: %+v", caller, args, res)
		}
		return res.Content[0].Text
	}
	for _, q := range [][2]string{{"dir-a", "{}"}, {"dir-a", `{"id":"dir-a"}`}, {"main-0001", `{"id":"dir-a"}`}} {
		raw := call(q[0], q[1], false)
		var got struct {
			ID, Name, Project, Notes string
			Policy                   string `json:"auto_review_policy"`
			Sessions                 []struct {
				ID                          string `json:"session_id"`
				Machine                     string `json:"machine_id"`
				Title, Source, Agent, State string
				Assistant                   bool
			}
			Tasks []struct {
				ID, Title, Phase string
				Repositories     []string
				Links            []struct{ URL, State, Ref string }
			}
			Routines []struct {
				Name, State, Schedule string
				Next                  time.Time `json:"next_run"`
			}
		}
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatal(err, raw)
		}
		if got.ID != "dir-a" || got.Name != "Release" || got.Project != "project" || got.Notes != "Check devices" || got.Policy != "on_demand" {
			t.Fatal(raw)
		}
		if len(got.Sessions) != 2 || got.Sessions[0].ID != "filed" || got.Sessions[0].Source != "owner" ||
			got.Sessions[0].Agent != "claude" || got.Sessions[0].Machine != "mac" || got.Sessions[0].Title != "filed" || got.Sessions[0].State == "" ||
			got.Sessions[1].ID != "opened" || got.Sessions[1].Source != "leader" || !got.Sessions[1].Assistant {
			t.Fatal(raw)
		}
		if len(got.Tasks) != 1 || got.Tasks[0].ID != "todo_active" || got.Tasks[0].Phase != "working" ||
			!slices.Equal(got.Tasks[0].Repositories, []string{"example/project"}) || len(got.Tasks[0].Links) != 2 || got.Tasks[0].Links[0].URL != directionPR ||
			got.Tasks[0].Links[0].State != "open" || got.Tasks[0].Links[1].Ref != "example/project#3" {
			t.Fatal(raw)
		}
		if len(got.Routines) != 2 || got.Routines[0].Name != "Verify" || got.Routines[0].State != "active" || got.Routines[0].Next.IsZero() ||
			got.Routines[1].State != "paused" || !got.Routines[1].Next.IsZero() {
			t.Fatal(raw)
		}
	}
	for _, id := range []string{"dir-ended", "past-public"} {
		if raw := call("main-0001", `{"id":"`+id+`"}`, false); !strings.Contains(raw, "ended_at") {
			t.Fatal(raw)
		}
	}
	for _, q := range [][2]string{{"dir-a", `{"id":"dir-b"}`}, {"ordinary", `{"id":"dir-a"}`}, {"ordinary", "{}"}, {"main-0001", "{}"},
		{"main-0001", `{"id":"past-private"}`}, {"main-0001", `{"id":"past-unknown"}`},
		{"main-0001", `{"id":"unknown"}`}, {"main-0001", `{"id":"dir-private"}`}, {"dir-private", "{}"}} {
		if text := call(q[0], q[1], true); text == "" || strings.Contains(text, "Check devices") {
			t.Fatal(text)
		}
	}
}

type directionConflictModule struct{}

func (directionConflictModule) Info() modapi.Info {
	return modapi.Info{ID: "direction-conflict", API: modapi.API, Origin: modapi.OriginBuiltin, MCPTools: []string{"direction_get", "direction_probe"}}
}

func (m directionConflictModule) Register(h modapi.Host) error {
	for _, name := range m.Info().MCPTools {
		err := h.AddMCPTool(modapi.MCPTool{Name: name, Description: "Test module tool", InputSchema: modapi.ToolSchema(`{"type":"object"}`),
			Run: func(context.Context, modapi.ToolCall) (modapi.ToolResult, error) {
				return modapi.ToolText("module"), nil
			}})
		if err != nil {
			return err
		}
	}
	return nil
}

func TestDirectionGetRejectsConflictingModule(t *testing.T) {
	store := newMemTodoStore()
	svc := assistant.New(assistant.Options{
		Store:   func() assistant.Store { return store },
		Hub:     g.ObservedHub{Hub: g.Inventory("mac")},
		Modules: []modapi.Module{directionConflictModule{}},
	})
	count := 0
	for _, tool := range svc.Tools(t.Context()) {
		switch tool.Name {
		case "direction_get":
			count++
		case "direction_probe":
			t.Error("a conflicting module kept its other tool")
		}
	}
	if count != 1 {
		t.Fatalf("got %d definitions of direction_get, want one", count)
	}
}
