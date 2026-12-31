package integration_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// The assistant's own list of agents leaves out an archived session that nobody is given, also while the rules' patterns alone do not say
// that they are about its folder. It has it again once the session is seen to be nobody's.
func TestAgentsListWithoutAnUnknownOwner(t *testing.T) {
	devs, b := ruledLookup(t)
	devs.homeless = true
	list := func() string {
		t.Helper()
		got := b.svc.Tool(b.ctx, assistant.ToolCall{Name: "agents_list", MachineID: "box", SessionID: "main", Arguments: json.RawMessage(`{"state":"archived"}`)})
		raw, _ := json.Marshal(got)
		return string(raw)
	}
	want := func(what string, unknown bool) {
		t.Helper()
		if text := list(); strings.Contains(text, "old-plain") != unknown || !strings.Contains(text, "old-site") {
			t.Errorf("%s: %s", what, text)
		}
	}
	want("no rule", true)
	devs.set(proto.AgentDirBlock)
	want("blocked", false)
	devs.nobodys("old-plain")
	want("seen to be nobody's", true)
}

// unknownTask is a task whose run is in a chat of Orca's that the archive has a record of, and one word that is told of it.
type unknownTask struct {
	task, machine, id, folder string
	archived, listed, bare    bool // bare: the row has no words of its own
	state, told               string
	closed                    bool
}

// tasksOfUnknownOwners is a manager with tasks, whose first answers are still to come: a rule blocks /bots/helper on the computer box unless
// it is told otherwise. kept is what the store has of the chats, and words what is told of each task.
func tasksOfUnknownOwners(t *testing.T, blocked bool, tasks ...unknownTask) (b fleetLookupBus, devs *ruledDevices, words map[string]string, kept func() string) {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	dsn, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	database, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	database.UseTodoState(statestore.Machine{})
	store, now := repositorystore.New(database), time.Now().UTC().Truncate(time.Millisecond)
	records, lists := map[string]archiveread.Record{}, map[string][]proto.Session{"box": nil, "remote": nil}
	words = map[string]string{}
	for _, c := range tasks {
		word := func(of string) string { return "SECRET " + of + " " + c.task + "." }
		row := proto.Session{MachineID: c.machine, SessionID: c.id, SourceKind: proto.SourceRuntime, SourceInstanceID: proto.EngineOrca, Agent: "claude", Cwd: c.folder, State: c.state,
			Status: map[string]string{proto.StateWorking: proto.StatusWorking}[c.state], UpdatedAt: now.Add(-3 * time.Hour)}
		if row.Status = cmp.Or(row.Status, proto.StatusIdle); !c.bare {
			row.Title, row.LastText, row.Asks, row.Activity, row.AttentionReason = word("title"), word("last"), word("asks"), word("activity"), word("attention")
			row.Work = &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Wait: word("wait"), Line: word("line"), TurnAt: now.Add(-3 * time.Hour),
				Closeout: &proto.Closeout{Status: proto.CloseoutNotDone, Waiting: word("waiting"), Missing: word("missing")}}
		}
		if c.listed {
			lists[c.machine] = append(lists[c.machine], row)
			row = archiveread.Snapshot(row)
		}
		records[archiveread.RuntimeListID(c.machine, c.id)] = archiveread.Record{Session: archiveread.KeepSession(row), Archived: c.archived, ChangedAt: now.Add(time.Minute)}
		id := "todo_" + c.task
		words[id] = word(c.told)
		if err := database.CreateTodo(t.Context(), db.TodoRow{ID: id, Title: "A task", CreatedAt: now.Add(-4 * time.Hour), UpdatedAt: now.Add(-3 * time.Hour)}); err != nil {
			t.Fatal(err)
		}
		if _, err := database.LinkTodoAgent(t.Context(), id, c.machine, c.id, word("link"), c.folder, "claude", "", now.Add(-4*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if c.closed {
			if _, err := database.EditTodo(t.Context(), id, db.TodoEdit{Done: &c.closed}, now.Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := store.PutSetting(t.Context(), "sessions.archived", records); err != nil {
		t.Fatal(err)
	}
	if err := store.PutSetting(t.Context(), settings.ProfileKey, map[string]any{"main": "main", "machine_id": "box", "leaders": []string{"lead"}}); err != nil {
		t.Fatal(err)
	}
	kept = func() string {
		t.Helper()
		var archive json.RawMessage
		_, err := store.Setting(t.Context(), "sessions.archived", &archive)
		rows, linked := database.ListAllTodoAgents(t.Context())
		if err != nil || linked != nil {
			t.Fatal(err, linked)
		}
		raw, _ := json.Marshal(rows)
		return string(archive) + string(raw)
	}
	devs = &ruledDevices{lookupTestDevices: &lookupTestDevices{Devices: devices.New(devices.Options{}), rows: lists}}
	if blocked {
		devs.set(proto.AgentDirBlock)
	}
	return fleetLookupPeer(t, store, devs), devs, words, kept
}

// read is the answer to a call of an app.
func (b fleetLookupBus) read(t *testing.T, method, path, body string) string {
	t.Helper()
	path, query, _ := strings.Cut(path, "?")
	reply, err := buswire.Call(b.ctx, b.peer, assistantwire.HTTPMethod, assistantwire.HTTPRequest{Method: method, Path: path, Query: query, Body: []byte(body)})
	if err != nil || reply.Status != http.StatusOK {
		t.Fatalf("%s: %d, %v: %s", path, reply.Status, err, reply.Body)
	}
	return string(reply.Body)
}

// Tasks go on with the sessions that nobody is given, and say no word of them: neither of a row that only the archive has, an old one with all
// that a row had then too, nor of one that the list of a computer still has from before, nor what the link of a run keeps of its chat's title,
// also of one that no longer works for its task. The direction that has one says none either, and the assistant is given none. That holds for the first answers of a manager and for the lists it has answered before. Which
// tasks there are, how they stand and how many are the same. The words are back as soon as the owners are known to be nobody or the rule is
// lifted, as nothing of them is changed where it is kept. The same session on another computer, and one in another folder, are told all the while.
func TestTasksOfUnknownOwners(t *testing.T) {
	b, devs, tasks, kept := tasksOfUnknownOwners(t, true,
		unknownTask{task: "asks", machine: "box", id: "asks", folder: "/bots/helper", archived: true, state: proto.StateNeedsYou, told: "link"},
		unknownTask{task: "back", machine: "box", id: "back", folder: "/bots/helper", state: proto.StateNeedsYou, told: "asks"},
		unknownTask{task: "works", machine: "box", id: "works", folder: "/bots/helper", state: proto.StateWorking, told: "activity"},
		unknownTask{task: "listed", machine: "box", id: "listed", folder: "/bots/helper", listed: true, state: proto.StateWorking, told: "title"},
		unknownTask{task: "listed-archived", machine: "box", id: "listed-archived", folder: "/bots/helper", archived: true, listed: true, state: proto.StateIdle, told: "link"},
		unknownTask{task: "bare", machine: "box", id: "bare", folder: "/bots/helper", bare: true, state: proto.StateWorking, told: "link"},
		unknownTask{task: "closed", machine: "box", id: "closed", folder: "/bots/helper", archived: true, state: proto.StateIdle, told: "link", closed: true},
		unknownTask{task: "left", machine: "box", id: "left", folder: "/bots/helper", listed: true, state: proto.StateWorking, told: "link", closed: true},
		unknownTask{task: "elsewhere", machine: "remote", id: "back", folder: "/bots/helper", state: proto.StateNeedsYou, told: "asks"},
		unknownTask{task: "site", machine: "box", id: "site", folder: "/work/site", state: proto.StateNeedsYou, told: "asks"},
	)
	before := kept()
	read := func(method, path, body string) string { t.Helper(); return b.read(t, method, path, body) }
	secret, moving := regexp.MustCompile(`SECRET \w+ [\w-]+\.`), regexp.MustCompile(`"(revision|write_seq|count_revision|todo_write_seq)":("[^"]*"|\d+),?`)
	var counts string
	filed := false // some of the chats are under a direction, by their own titles or with one that is kept
	look := func(what string, told ...string) {
		t.Helper()
		told = append(slices.Clone(told), "elsewhere", "site")
		only := func(where, body string, its ...string) {
			t.Helper()
			for _, words := range secret.FindAllString(body, -1) {
				if task := strings.TrimSuffix(strings.Fields(words)[2], "."); !slices.Contains(told, task) || len(its) > 0 && its[0] != task {
					t.Errorf("%s: %s says %q", what, where, words)
				}
			}
		}
		var listed struct {
			Counts json.RawMessage `json:"counts"`
			Todos  []struct {
				ID   string
				View struct{ Phase, List string }
			}
		}
		for _, path := range []string{"/api/v1/todos", "/api/v1/todos", "/api/v1/todos?fields=list", "/api/v1/tasks", "/api/v1/assistant/directions/tree"} {
			body := read(http.MethodGet, path, "")
			only(path, body)
			if path == "/api/v1/todos" {
				if err := json.Unmarshal([]byte(body), &listed); err != nil {
					t.Fatal(err)
				}
				for id, words := range tasks {
					if task := strings.TrimPrefix(id, "todo_"); !strings.Contains(body, `"`+id+`"`) || strings.Contains(body, words) != slices.Contains(told, task) {
						t.Errorf("%s: %s in the list: %t, with %q: %t", what, id, strings.Contains(body, `"`+id+`"`), words, strings.Contains(body, words))
					}
				}
			}
		}
		stand := fmt.Sprintf("%s %v", moving.ReplaceAllString(string(listed.Counts), ""), listed.Todos)
		if counts = cmp.Or(counts, stand); counts != stand {
			t.Errorf("%s: the tasks stand at\n%s, before at\n%s", what, stand, counts)
		}
		tool := func(name, args string) string {
			raw, _ := json.Marshal(b.svc.Tool(b.ctx, assistant.ToolCall{Name: name, MachineID: "box", SessionID: "main", Arguments: json.RawMessage(args)}))
			return string(raw)
		}
		context, _ := json.Marshal(b.svc.Context(b.ctx, assistant.ContextParams{MachineID: "box", SessionID: "main"}))
		if only("what the assistant is given", string(context)); !strings.Contains(string(context), "SECRET last site.") {
			t.Errorf("%s: the assistant is given %s", what, context)
		}
		detail := read(http.MethodGet, "/api/v1/assistant/directions/lead", "")
		only("the direction", detail)
		only("the direction, for the assistant", tool("direction_get", `{"id":"lead"}`))
		if filed && (!strings.Contains(detail, `"listed"`) || strings.Contains(detail, "SECRET title listed.") != slices.Contains(told, "listed")) {
			t.Errorf("%s: the direction is %s", what, detail)
		}
		for id := range tasks {
			task := strings.TrimPrefix(id, "todo_")
			for _, path := range []string{"/api/v1/todos/%s", "/api/v1/todos/%s/timeline", "/api/v1/todos/%s/journey", "/api/v1/tasks/%s", "/api/v1/tasks/%s/rounds"} {
				only(path, read(http.MethodGet, strings.ReplaceAll(path, "%s", id), ""), task)
			}
			for _, name := range []string{"todo_get", "task_get"} {
				got := tool(name, `{"id":"`+id+`"}`)
				if only(name, got, task); strings.Contains(got, "SECRET link "+task+".") != slices.Contains(told, task) {
					t.Errorf("%s: %s: %s", what, name, got)
				}
			}
			only("a write", read(http.MethodPatch, "/api/v1/todos/"+id, `{"title":"A task"}`), task)
			only("a write of a task", read(http.MethodPatch, "/api/v1/tasks/"+id, `{"title":"A task"}`), task)
		}
	}
	change := func(how func()) {
		how()
		b.svc.HiddenAgentDirsChanged("box") // as the devices say it
	}
	all := []string{"asks", "back", "works", "listed", "listed-archived", "bare", "closed", "left"}
	look("the first answers")
	change(func() { devs.nobodys("asks", "listed", "closed") })
	look("some are seen to be nobody's", "asks", "listed", "closed")
	change(func() { devs.nobodys() })
	look("which is taken back")
	change(func() { devs.set("") })
	look("lifted", all...)
	for _, id := range []string{"back", "listed", "left", "site"} { // the tree has the one that is left by itself: it still works, but not for a task
		read(http.MethodPut, "/api/v1/assistant/sessions/box/"+id+"/direction", `{"direction":"lead"}`)
	}
	filed = true
	change(func() { devs.set(proto.AgentDirHide) })
	look("only hidden", all...)
	change(func() { devs.set(proto.AgentDirBlock) })
	look("blocked after the lists were told")
	for id := range tasks {
		if id == "todo_closed" || id == "todo_left" || id == "todo_elsewhere" || id == "todo_site" {
			continue
		}
		for _, mark := range [][3]string{{http.MethodPut, "/restored", ""}, {http.MethodPut, "/someday", `{"until":"2099-01-01T00:00:00Z"}`}, {http.MethodDelete, "/someday", ""}, {http.MethodDelete, "/thread", ""},
			{http.MethodPut, "/external-run", `{"source":"ci","run_id":"1","status":"running","updated_at":"2026-01-01T00:00:00Z"}`}, {http.MethodDelete, "/external-run", ""}, {http.MethodPut, "/seen", `{"seen":true}`}} {
			if body := read(mark[0], "/api/v1/todos/"+id+mark[1], mark[2]); !strings.Contains(body, id) || secret.MatchString(body) {
				t.Errorf("%s %s: %s", mark[0], mark[1], body)
			}
		}
	}
	if after := kept(); after != before {
		t.Errorf("what is kept has changed:\n%s\nfrom\n%s", after, before)
	}
}

// The list of tasks that was told last is not told again when a rule is set or lifted, or an owner is known, though nothing of the tasks and
// their runs has changed: a task that is done looks at no session.
func TestTheListOfDoneTasksFollowsTheRules(t *testing.T) {
	b, devs, words, _ := tasksOfUnknownOwners(t, false, unknownTask{task: "closed", machine: "box", id: "closed", folder: "/bots/helper", archived: true, state: proto.StateIdle, told: "link", closed: true})
	for _, step := range []struct {
		what string
		now  func()
		told bool
	}{
		{"no rule", func() {}, true}, {"blocked", func() { devs.set(proto.AgentDirBlock) }, false}, {"nobody's", func() { devs.nobodys("closed") }, true},
		{"not known any more", func() { devs.nobodys() }, false}, {"lifted", func() { devs.set("") }, true},
	} {
		step.now()
		b.svc.HiddenAgentDirsChanged("box")
		for range 2 { // the second is the one that is kept
			if body := b.read(t, http.MethodGet, "/api/v1/todos", ""); strings.Contains(body, words["todo_closed"]) != step.told || !strings.Contains(body, `"todo_closed"`) {
				t.Errorf("%s: %s", step.what, body)
			}
		}
	}
}
