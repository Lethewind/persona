package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/larkxdm"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// refusedMail says whether c's mail_list was refused, and nothing reached the owner's mail.
func refusedMail(w *visitorWorld, c platformtest.VisitorConversation) bool {
	before := w.ext.Last()
	_, refused := c.Call("mail_list", `{}`)
	return refused && w.ext.Last() == before
}

// tasks is the schedule's task ids by title, as the app lists them.
func (w *visitorWorld) tasks() map[string]string {
	var list struct {
		Tasks []struct{ ID, Title string } `json:"tasks"`
	}
	must(w.t, json.Unmarshal(w.serve("GET", "/api/v1/assistant/tasks", nil), &list))
	out := map[string]string{}
	for _, t := range list.Tasks {
		out[t.Title] = t.ID
	}
	return out
}

// agentPrompt is the prompt of the Agent start the computers were asked for last.
func (w *visitorWorld) agentPrompt() string {
	starts := w.hub.agentStarts()
	return fmt.Sprint(starts[len(starts)-1]["prompt"])
}

// planned starts plan args from session's call of task_plan (the owner's Start, when it waits for it) and gives the
// session of the Agent its first start made, once it is linked to its to-do; while that start is under way, probe is run on it.
func (w *visitorWorld) planned(session string, conversation bool, args string, probe func(agent string)) string {
	w.t.Helper()
	made := make(chan string, 1)
	w.hub.on(func(method, id string) {
		if method == assistant.DeviceSessionStart {
			select { // the first start's
			case made <- id:
				probe(id)
			default:
			}
		}
	}, nil)
	defer w.hub.on(nil, nil)
	out, refused := w.on(session, session, conversation).Call("task_plan", args)
	if refused {
		w.t.Fatalf("task_plan: %s", out)
	}
	for _, word := range strings.Fields(out) {
		if word = strings.Trim(word, ".,;:()"); strings.HasPrefix(word, "plan_") && strings.Contains(out, "Start") {
			w.serve("POST", "/api/v1/task-plans/"+word+"/start", nil)
		}
	}
	ctx, cancel := context.WithTimeout(w.t.Context(), time.Minute)
	defer cancel()
	select {
	case id := <-made:
		if !pollGuidedUntil(time.Minute, func() bool {
			agents, err := w.db.ListAllTodoAgents(ctx)
			return err == nil && slices.ContainsFunc(agents, func(a db.TodoAgentRow) bool { return a.SessionID == id })
		}) {
			w.t.Fatalf("the planned Agent %s was never linked", id)
		}
		return id
	case <-ctx.Done():
		w.t.Fatalf("the plan never started: %s", out)
	}
	return ""
}

// Every start a visitor's tree makes is kept as theirs under the id the hub gives it before its computer is asked:
// a planned task's Agent while it starts, and what an Agent's or a conversation's start made though its answer was
// lost, now and after a restart. A start on a runtime that picks its own id, or whose record cannot be saved, is not
// made; the owner's starts go on as before.
func TestVisitorStartsAreKeptBeforeTheyAreMade(t *testing.T) {
	w := newVisitorWorld(t)
	t.Run("a planned task's Agent", func(t *testing.T) {
		closed := false
		w.planned(w.full, true, `{"tasks":[{"title":"Check the visitor's numbers","prompt":"Read the numbers report","machine":"server",`+
			`"cwd":"/home/u/work/numbers","role":"worker","readonly":true,"why":"the repository is there","goal":"the visitor knows the numbers"}]}`,
			func(agent string) {
				c := w.on("planned Agent starting", agent, false)
				closed = !slices.Contains(c.Tools(), "mail_list") && refusedMail(w, c)
			})
		if !closed {
			t.Error("the planned Agent had the owner's mail while it started")
		}
	})
	lost := map[string]string{}
	for _, tool := range []string{"agent_start", "conversation_new"} {
		t.Run(tool+" whose answer was lost", func(t *testing.T) {
			w.hub.on(nil, func(string, string) error { return rpc.ErrClosed })
			defer w.hub.on(nil, nil)
			args, before := `{"text":"look again"}`, w.hub.last("server")
			if tool == "agent_start" {
				args = `{"machine":"server","cwd":"/home/u/work/notes","prompt":"compile the release notes"}`
			}
			out, _ := w.on("full session", w.full, true).Call(tool, args)
			if lost[tool] = w.hub.last("server"); lost[tool] == before {
				t.Fatalf("%s made nothing: %s", tool, out)
			}
			w.hub.on(nil, nil)
			if c := w.on("what it made", lost[tool], tool == "conversation_new"); !refusedMail(w, c) {
				t.Errorf("%s ran mail_list", c.Who)
			}
		})
	}
	t.Run("a runtime that picks its own id", func(t *testing.T) {
		starts := len(w.hub.agentStarts())
		out, refused := w.on("full session", w.full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/codex","launcher":"codex","prompt":"port the parser"}`)
		if !refused || !strings.Contains(out, "picks its own") || len(w.hub.agentStarts()) != starts {
			t.Errorf("a visitor's Agent on a runtime that picks its own id was started: %s", out)
		}
		if out, _ := w.on("owner", "owner-main", true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/codex","launcher":"codex","prompt":"port the parser"}`); strings.Contains(out, "picks its own") {
			t.Errorf("the owner's Agent on codex: %s", out)
		}
	})
	t.Run("a record that cannot be saved", func(t *testing.T) {
		w.restart(&platformtest.FailingSettings{DB: w.db, Unwritable: []string{"assistant.larkx_dm_visitor_starts"}})
		defer w.restart(w.db)
		for tool, args := range map[string]string{"conversation_new": `{"text":"look"}`, "agent_start": `{"machine":"server","cwd":"/home/u/work/summary","prompt":"draft the summary"}`} {
			last := w.hub.last("server")
			if out, refused := w.on("full session", w.full, true).Call(tool, args); !refused || w.hub.last("server") != last {
				t.Errorf("a visitor's %s was made without its record: %s", tool, out)
			}
		}
		w.open("owner-main", "agent_start") // the owner's starts need none
		w.open("owner-main", "conversation_new")
	})
	w.restart(w.db)
	for tool, id := range lost {
		if c := w.on(tool+"'s after a restart", id, tool == "conversation_new"); !refusedMail(w, c) {
			t.Errorf("%s ran mail_list", c.Who)
		}
	}
}

// A visitor's start touches none of the owner's sessions: the owner's main conversation and Agents, and one the owner
// starts by hand while it is under way (no origin, custody or to-do of its own) keep the owner's mail and start and
// schedule work as theirs, also once the visitor's start lost its answer and after a restart.
func TestVisitorStartsLeaveTheOwnersSessionsAlone(t *testing.T) {
	w := newVisitorWorld(t)
	inStart, release, done := make(chan string, 1), make(chan struct{}), make(chan struct{})
	var visitors atomic.Value // the visitor's start: held until released, its answer lost
	w.hub.on(func(method, session string) {
		if method == assistant.DeviceSessionStart && visitors.CompareAndSwap(nil, session) {
			inStart <- session
			<-release
		}
	}, func(_, session string) error {
		if visitors.Load() == session {
			return rpc.ErrClosed
		}
		return nil
	})
	go func() {
		defer close(done)
		w.on("full session", w.full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/changelog","prompt":"write the changelog"}`)
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	select {
	case <-inStart:
	case <-ctx.Done():
		t.Fatal("the visitor's start never reached its computer")
	}
	w.hub.list("server", proto.Session{SessionID: "owner-by-hand", MachineID: "server", Agent: "claude", Launcher: "claude", Cwd: "/home/u/work/proj",
		Status: proto.StatusWorking, UpdatedAt: w.at})
	owners := func(phase string) {
		for _, c := range []platformtest.VisitorConversation{w.on("owner", "owner-main", true), w.on("the owner's Agent there before", "agent-1", false),
			w.on("the owner's Agent started by hand", "owner-by-hand", false)} {
			if out, refused := c.Call("mail_list", `{}`); refused {
				t.Errorf("%s: %s was refused mail_list: %s", phase, c.Who, out)
			}
		}
		if out, refused := w.on("by hand", "owner-by-hand", false).Call("dispatch_start", `{"machine":"box","cwd":"/home/u/work/box","prompt":"build on box"}`); refused {
			t.Errorf("%s: the owner's Agent started by hand could not dispatch: %s", phase, out)
		}
	}
	owners("while the visitor's start is under way")
	close(release)
	<-done
	w.hub.on(nil, nil)
	owners("once its answer was lost")
	w.restart(w.db)
	owners("after a restart")
}

// A visitor's task leader's workers, and a visitor's scheduled run whose own record lost its mark, are the visitor's:
// what they start is handed none of the owner's notes or projects and has none of the owner's tools while it starts;
// the run's context has none of the owner's personal to-dos.
func TestVisitorLeadersAndRunsHandNothingOfTheOwners(t *testing.T) {
	w := newVisitorWorld(t)
	w.hub.app(assistant.AppPlugins, assistant.PluginsProjectContext, func(json.RawMessage) (any, error) {
		return assistantwire.ExtensionContextResult{Blocks: []assistantwire.ExtensionContextBlock{{Project: "visitor-proj", Name: "notes",
			Text: "EXT-PROJECT-SECRET"}}}, nil
	})
	must(t, w.db.CreateTodo(t.Context(), db.TodoRow{ID: "todo_personal", Title: "PERSONAL-TODO-PRIVATE", ItemType: db.ItemTypePersonal,
		CreatedAt: w.at, UpdatedAt: w.at}))
	worker := func(t *testing.T, session string, conversation bool) {
		t.Helper()
		closed := false
		w.planned(session, conversation, `{"tasks":[{"title":"Inspect the visitor's files `+session+`","prompt":"List the files","machine":"server",`+
			`"cwd":"/home/u/work/files","role":"worker","readonly":true,"why":"the files are there","goal":"the files are listed"}]}`, func(agent string) {
			c := w.on("the worker starting", agent, false)
			closed = !slices.Contains(c.Tools(), "mail_list") && refusedMail(w, c)
		})
		if prompt := w.agentPrompt(); strings.Contains(prompt, "AGENT-NOTE-PRIVATE") || strings.Contains(prompt, "EXT-PROJECT-SECRET") || !closed {
			t.Errorf("what %s started had the owner's (tools closed while starting: %v):\n%s", session, closed, prompt)
		}
	}
	t.Run("a task leader's worker", func(t *testing.T) {
		leader := w.planned(w.full, true, `{"tasks":[{"title":"Lead the visitor's review","prompt":"Coordinate the review","machine":"server",`+
			`"cwd":"/home/u/work/review","role":"leader","readonly":true,"why":"the repository is there","goal":"the review is done"}]}`, func(string) {})
		worker(t, leader, false)
	})
	t.Run("a scheduled run whose own record lost its mark", func(t *testing.T) {
		id, out := w.followUp(w.full, `{"prompt":"check the status","title":"visitor later"}`)
		if id == "" {
			t.Fatalf("follow-up: %s", out)
		}
		run := w.run(id)
		platformtest.LoseVisitorMarks(t, w.db, "assistant.origins", run)
		w.restart(w.db)
		if got := w.context(run); strings.Contains(got, "PERSONAL-TODO-PRIVATE") {
			t.Errorf("the run's context has the owner's to-dos:\n%s", got)
		}
		worker(t, run, true)
	})
}

// A visitor's Agent whose custody could not be written and whose to-do is done stays theirs, however many starts are
// kept after it: what keeps it is never dropped for room.
func TestVisitorStartsAreKeptForGood(t *testing.T) {
	w := newVisitorWorld(t)
	w.restart(noCustody{w.db})
	agent := w.open(w.full, "agent_start")
	var book map[string]json.RawMessage
	_, err := w.db.Setting(t.Context(), "assistant.larkx_dm_visitor_starts", &book)
	must(t, err)
	for key, entry := range maps.Clone(book) { // as many later ones as a book holds and more, kept as it keeps them
		var at map[string]any
		if !strings.HasSuffix(key, agent) {
			continue
		} else if json.Unmarshal(entry, &at) == nil && at["at"] != nil {
			at["at"] = time.Now().Add(time.Hour)
			entry, _ = json.Marshal(at)
		}
		for i := range 4200 {
			book[strings.TrimSuffix(key, agent)+fmt.Sprint("later-", i)] = entry
		}
	}
	must(t, w.db.PutSetting(t.Context(), "assistant.larkx_dm_visitor_starts", book))
	w.restart(w.db)
	w.open(w.full, "agent_start")
	todos, err := w.db.ListTodos(t.Context())
	must(t, err)
	for _, row := range todos {
		if row.Origin == w.full {
			done := true
			_, err := w.db.UpdateTodo(t.Context(), row.ID, nil, nil, &done, time.Now().UTC())
			must(t, err)
		}
	}
	w.restart(w.db)
	if c := w.on("the visitor's Agent", agent, false); !refusedMail(w, c) {
		t.Errorf("%s ran mail_list", c.Who)
	}
}

// noCustody is a database whose custody records cannot be written.
type noCustody struct{ *db.DB }

func (noCustody) PutCustody(context.Context, db.CustodyRow) error {
	return errors.New("custody cannot be written")
}

// toggled is a database whose settings keys fail to read while down is set, and to save while unsaved is.
type toggled struct {
	*db.DB
	keys          []string
	down, unsaved atomic.Bool
}

func (s *toggled) Setting(ctx context.Context, key string, out any) (bool, error) {
	if slices.Contains(s.keys, key) && s.down.Load() {
		return false, fmt.Errorf("the database cannot read %s", key)
	}
	return s.DB.Setting(ctx, key, out)
}

func (s *toggled) PutSetting(ctx context.Context, key string, v any) error {
	if slices.Contains(s.keys, key) && s.unsaved.Load() {
		return fmt.Errorf("the database cannot write %s", key)
	}
	return s.DB.PutSetting(ctx, key, v)
}

// outage is a toggled database whose custody records cannot be written either.
type outage struct{ *toggled }

func (outage) PutCustody(context.Context, db.CustodyRow) error {
	return errors.New("custody cannot be written")
}

// A visitor's full session whose origin could not be saved is not started, and starting it again under the same id
// once the origins save notes it as the visitor's, in the database too: a failed save is not taken for one that held.
func TestVisitorStartsNoteTheirOriginOrDoNotStart(t *testing.T) {
	w := newVisitorWorld(t)
	flaky := &toggled{DB: w.db, keys: []string{"assistant.origins"}}
	w.restart(flaky)
	p := assistant.StartParams{Text: "How is the project?", MachineID: "server", NewSessionID: "visit-again", Origin: assistant.OriginChannel, OriginRef: "larkx"}
	p.Visitor, p.DMVisitor = true, "visit-again"
	flaky.unsaved.Store(true)
	if _, err := w.s.Start(t.Context(), p); err == nil || w.hub.listed("server", "visit-again") {
		t.Fatalf("a full session started without its origin saved: %v", err)
	}
	flaky.unsaved.Store(false)
	if _, err := w.s.Start(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	var origins map[string]map[string]any
	if _, err := w.db.Setting(t.Context(), "assistant.origins", &origins); err != nil || origins["visit-again"]["dm"] != "visit-again" {
		t.Errorf("the origin saved for the full session: %v %v", origins["visit-again"], err)
	}
	w.restart(w.db)
	if c := w.on("the full session after a restart", "visit-again", true); !refusedMail(w, c) {
		t.Errorf("%s ran mail_list", c.Who)
	}
}

// While larkx's book or the origins cannot be read, every conversation reads as a visitor's might (fail closed) and
// opens, schedules and starts nothing, with nothing noted; once they read again, the owner's own work as before, now
// and after a restart, and what the owner opens, schedules and starts is theirs.
func TestUnreadableVisitorBooksLockNothingIn(t *testing.T) {
	for _, key := range []string{"assistant.larkx_dm_sessions", "assistant.origins", "assistant.larkx_dm_visitor_starts"} {
		t.Run(key, func(t *testing.T) {
			w := newVisitorWorld(t)
			flaky := &toggled{DB: w.db, keys: []string{key}}
			w.restart(flaky)
			flaky.down.Store(true)
			owner := w.on("owner", "owner-main", true)
			if out, refused := owner.Call("mail_list", `{}`); !refused {
				t.Errorf("the owner's mail was read while whose conversation it is could not be told: %s", out)
			}
			last := w.hub.last("server")
			for tool, args := range map[string]string{"conversation_new": `{"text":"look"}`, "agent_start": `{"machine":"server","cwd":"/home/u/work/summary","prompt":"draft the summary"}`} {
				if out, refused := owner.Call(tool, args); !refused || w.hub.last("server") != last {
					t.Errorf("%s ran while it could not be told: %s", tool, out)
				}
			}
			if id, out := w.followUp("owner-main", `{"prompt":"later","title":"while down"}`); id != "" {
				t.Errorf("schedule_followup ran while it could not be told: %s", out)
			}
			flaky.down.Store(false)
			child := w.open("owner-main", "conversation_new")
			agent := w.open("owner-main", "agent_start")
			id, out := w.followUp("owner-main", `{"prompt":"later","title":"after"}`)
			if id == "" {
				t.Fatalf("schedule_followup after: %s", out)
			}
			w.restart(w.db)
			for _, c := range []platformtest.VisitorConversation{owner, w.on("owner's child", child, true), w.on("owner's Agent", agent, false),
				w.on("owner's scheduled run", w.run(id), true)} {
				if out, refused := c.Call("mail_list", `{}`); refused {
					t.Errorf("%s is locked out: %s", c.Who, out)
				}
			}
			if _, ok := w.tasks()["while down"]; ok {
				t.Error("what was asked while it could not be told was scheduled")
			}
		})
	}
}

// A visitor's tree stays theirs however deep: a conversation its child opened, an Agent that one started, the Agent
// that one spawned and the one it dispatched to another computer, across restarts, once the to-do is done, and when
// the conversations' own marks are lost.
func TestVisitorTreeHoldsAcrossRestartsAndClosedTodos(t *testing.T) {
	w := newVisitorWorld(t)
	grandchild := w.open(w.child, "conversation_new")
	agent := w.open(grandchild, "agent_start")
	spawned, out := "", ""
	if out, _ = w.on("its Agent", agent, false).Call("task_spawn", `{"title":"Look at foo","prompt":"Read foo.go and report."}`); out != "" {
		var receipt struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal([]byte(out), &receipt)
		spawned = receipt.SessionID
	}
	dispatched := ""
	if out, refused := w.on("its Agent", agent, false).Call("dispatch_start", `{"machine":"box","cwd":"/home/u/work/box","prompt":"build on box"}`); !refused {
		dispatched = w.hub.last("box")
	} else {
		t.Errorf("dispatch_start: %s", out)
	}
	if spawned == "" {
		t.Errorf("task_spawn: %s", out)
	}
	check := func(phase string) {
		for _, c := range []platformtest.VisitorConversation{w.on("child", w.child, true), w.on("grandchild", grandchild, true),
			w.on("its Agent", agent, false), w.on("the Agent it spawned", spawned, false)} {
			if c.Who == "the Agent it spawned" && spawned == "" {
				continue
			}
			if slices.Contains(c.Tools(), "mail_list") || !refusedMail(w, c) {
				t.Errorf("%s: %s has the owner's mail", phase, c.Who)
			}
		}
		if dispatched != "" {
			c := platformtest.On(t, func(ctx context.Context, m, method string, p json.RawMessage) (any, bool, error) {
				return w.s.NodeRequest(ctx, "box", method, p)
			}, "the Agent it dispatched", dispatched, false)
			if !refusedMail(w, c) {
				t.Errorf("%s: %s has the owner's mail", phase, c.Who)
			}
		}
	}
	check("now")
	w.restart(w.db)
	check("after a restart")
	todos, err := w.db.ListTodos(t.Context())
	must(t, err)
	for _, row := range todos {
		if row.Origin == grandchild { // the Agent's
			done := true
			_, err := w.db.UpdateTodo(t.Context(), row.ID, nil, nil, &done, time.Now().UTC())
			must(t, err)
		}
	}
	w.restart(w.db)
	check("its to-do done")
	platformtest.LoseVisitorMarks(t, w.db, "assistant.origins", w.child)
	platformtest.LoseVisitorMarks(t, w.db, "assistant.origins", grandchild)
	w.restart(w.db)
	check("the conversations' marks lost")
}

// A visitor's conversation and Agent are offered and run none of the owner's tools, whatever the owner's folding, under
// any of their names (as listed, with the namespace, through persona_tool_call), and nothing reaches the extensions.
func TestVisitorAllowListClosesEveryOtherTool(t *testing.T) {
	w := newVisitorWorld(t)
	var cfg assistant.Settings
	_, err := w.db.Setting(t.Context(), settings.ProfileKey, &cfg)
	must(t, err)
	off := false
	cfg.ToolFolding, cfg.ToolFoldingSensitive = &off, "fold"
	must(t, w.db.PutSetting(t.Context(), settings.ProfileKey, cfg))
	w.restart(w.db)
	closed := []string{"mail_list", "mail_search", "mail_send", "mail_save_attachment", "lark_chats", "lark_messages", "larkcli_messages",
		"lark_agent_reply", "imessage_chats", "imessage_send", "message_send", "calendar_events", "phone_contacts_search", "iphone_look", "iphone_do",
		"computer_state", "computer_run", "browser_look", "browser_run", "subscription_list", "meeting_start", "cloud_host_action", "orca_status",
		"extx_notes", "persona_settings", "list_places", "save_place", "inbox_folders", "inbox_replay", "inbox_post", "inbox_draft",
		"file_transfer", "a2a_sessions", "a2a_send", "kb_folder_search", "kb_folder_read", "kb_agent_search", "kb_agent_read", "owner_messages",
		"decisions_query", "rulebook_read", "task_links", "kb_update", "secret_run", "a_tool_added_later"}
	for _, c := range []platformtest.VisitorConversation{w.on("full session", w.full, true), w.on("its Agent", w.agent, false)} {
		before, tools := w.ext.Last(), c.Tools()
		for _, name := range closed {
			if slices.Contains(tools, name) {
				t.Errorf("%s is offered %s", c.Who, name)
			}
			meta, _ := json.Marshal(map[string]any{"name": name, "arguments": map[string]any{}})
			inner, args, _ := compat.FoldInnerCall("mcp__persona__persona_tool_call", meta)
			for _, call := range [][2]string{{name, `{}`}, {"mcp__persona__" + name, `{}`}, {inner, string(args)}} {
				if out, refused := c.Call(call[0], call[1]); !refused || !strings.Contains(out, "visitor") {
					t.Errorf("%s ran %s: %s", c.Who, call[0], out)
				}
			}
		}
		if w.ext.Last() != before {
			t.Errorf("%s reached the extensions: %s", c.Who, w.ext.Last())
		}
	}
}

// What a visitor's conversation keeps reaches nothing of the owner's: its follow-up cannot wake on, fill or post to
// the owner's chats or Inbox, it lists and cancels its own tree's follow-ups alone, todo_get leaves out the owner's
// decisions, repositories and start errors (for the read-only tier too), and the Agents it starts are handed none of
// what the extensions wrote of the owner's projects.
func TestVisitorKeptToolsReachNothingOfTheOwners(t *testing.T) {
	w := newVisitorWorld(t)
	full := w.on("full session", w.full, true)
	var threads atomic.Int32
	w.hub.app(assistant.AppInbox, assistantwire.InboxThreadPage, func(json.RawMessage) (any, error) {
		threads.Add(1)
		return connector.ThreadPage{Chat: connector.ThreadChat{ID: "oc_ceo", Kind: "dm", Name: "CEO-PRIVATE-DM"}}, nil
	})
	for _, extra := range []string{`"wake_on":{"source":"lark","chat":"oc_ceo"}`, `"inbox":"result"`, `"delivery":{"chat_id":"oc_ceo"}`,
		`"Wake_On":{"source":"lark","chat":"oc_ceo"}`, `"Inbox":"every","Inbox_Source":"ceo","Inbox_Folder":"work"`, `"DELIVERY":{"chat_id":"oc_ceo"}`,
		`"wake_on":null,"wAKE_oN":{"source":"lark","chat":"oc_ceo"}`} { // as json reads them: whatever their case
		if id, out := w.followUp(w.full, `{"prompt":"watch","title":"watch",`+extra+`}`); id != "" || strings.Contains(out, "CEO-PRIVATE-DM") {
			t.Errorf("a visitor's follow-up with %s: %s", extra, out)
		}
	}
	if threads.Load() != 0 {
		t.Error("a visitor's follow-up read the owner's chat")
	}
	for _, c := range []platformtest.VisitorConversation{full, w.on("its Agent", w.agent, false), w.on("owner", "owner-main", true)} {
		if out, _ := c.Call("kb_folder_read", `{"source":"notes","path":"plans.md"}`); strings.Contains(out, "FOLDER-PRIVATE") != (c.Who == "owner") {
			t.Errorf("%s kb_folder_read: %s", c.Who, out)
		}
	}
	ownerTask, _ := w.followUp("owner-main", `{"prompt":"check the wire","title":"OWNER-PRIVATE-WIRE"}`)
	theirs, _ := w.followUp(w.full, `{"prompt":"check the build","title":"VISITOR-OWN"}`)
	if out, _ := full.Call("list_followups", `{}`); strings.Contains(out, "OWNER-PRIVATE-WIRE") || strings.Contains(out, ownerTask) || !strings.Contains(out, theirs) {
		t.Errorf("list_followups:\n%s", out)
	}
	if out, refused := full.Call("cancel_followup", `{"id":"`+ownerTask+`"}`); !refused || w.tasks()["OWNER-PRIVATE-WIRE"] == "" {
		t.Errorf("the visitor cancelled the owner's follow-up: %s", out)
	}
	if out, refused := full.Call("cancel_followup", `{"id":"`+theirs+`"}`); refused {
		t.Errorf("the visitor could not cancel its own: %s", out)
	}
	if out, _ := w.on("owner", "owner-main", true).Call("list_followups", `{}`); !strings.Contains(out, "OWNER-PRIVATE-WIRE") {
		t.Errorf("the owner's list_followups:\n%s", out)
	}

	_, err := w.db.InsertTodoDecision(t.Context(), db.TodoDecisionRow{ID: "dec_priv", TodoID: "todo_visitor", Question: "Budget?",
		Choice: "TODO-DECISION-PRIVATE", Reason: "board only", Source: "user"})
	must(t, err)
	must(t, w.db.PutSetting(t.Context(), "assistant.repositories", struct {
		Revision     int64                         `json:"revision"`
		Repositories []assistant.RepositoryBinding `json:"repositories"`
	}{1, []assistant.RepositoryBinding{{ID: "repo_secret", Name: "secret-repo", CloneURL: "https://github.com/org/secret-repo",
		Identity: repository.Identity{Provider: "github", InstanceURL: "https://github.com", Path: "org/secret-repo", CanonicalURL: "https://github.com/org/secret-repo"}}}}))
	zero, one := int64(0), int64(1)
	w.serve("PUT", "/api/v1/todos/todo_visitor/repositories", repository.SetInput{ExpectedRevision: &zero, ExpectedCatalogRevision: &one,
		Repositories: []repository.TaskInput{{RepoID: "repo_secret", Links: []repository.LinkInput{{URL: "https://github.com/org/secret-repo/pull/9",
			Title: "REPO-LINK-PRIVATE", Role: repository.LinkRoleReference}}}}})
	for _, c := range []platformtest.VisitorConversation{full, w.on("read-only guest", w.readOnly, true), w.on("owner", "owner-main", true)} {
		out, refused := c.Call("todo_get", `{"id":"todo_visitor"}`)
		private := strings.Contains(out, "TODO-DECISION-PRIVATE") || strings.Contains(out, "REPO-LINK-PRIVATE")
		if refused || private != (c.Who == "owner") || !strings.Contains(out, "TODO-SHARED") {
			t.Errorf("%s todo_get (refused %v):\n%s", c.Who, refused, out)
		}
	}

	w.hub.app(assistant.AppPlugins, assistant.PluginsProjectContext, func(json.RawMessage) (any, error) {
		return assistantwire.ExtensionContextResult{Blocks: []assistantwire.ExtensionContextBlock{{Project: "visitor-proj", Name: "notes",
			Text: "EXT-PROJECT-SECRET"}}}, nil
	})
	for _, c := range []struct{ session, want string }{{w.full, ""}, {"owner-main", "EXT-PROJECT-SECRET"}} {
		w.open(c.session, "agent_start")
		starts := w.hub.agentStarts()
		if prompt := fmt.Sprint(starts[len(starts)-1]["prompt"]); strings.Contains(prompt, "EXT-PROJECT-SECRET") != (c.want != "") {
			t.Errorf("%s's Agent's start prompt:\n%s", c.session, prompt)
		}
	}
}

// A visitor's scheduled run gets a context of its own: none of the owner's personal to-dos, others' tasks, notes or
// life; the owner's own scheduled run still gets them. Nor does todo_list give a visitor's conversation, or the read-only
// guest, the owner's personal to-dos.
func TestVisitorScheduledRunContextIsItsOwn(t *testing.T) {
	w := newVisitorWorld(t)
	must(t, w.db.CreateTodo(t.Context(), db.TodoRow{ID: "todo_personal", Title: "PERSONAL-TODO-PRIVATE", ItemType: db.ItemTypePersonal,
		CreatedAt: w.at, UpdatedAt: w.at}))
	theirs, out := w.followUp(w.full, `{"prompt":"check the status","title":"visitor later"}`)
	owners, _ := w.followUp("owner-main", `{"prompt":"check the status","title":"owner later"}`)
	if theirs == "" || owners == "" {
		t.Fatalf("follow-ups: %s", out)
	}
	w.restart(w.db)
	for _, c := range []platformtest.VisitorConversation{w.on("full session", w.full, true), w.on("read-only guest", w.readOnly, true), w.on("owner", "owner-main", true)} {
		if out, _ := c.Call("todo_list", `{}`); strings.Contains(out, "PERSONAL-TODO-PRIVATE") != (c.Who == "owner") {
			t.Errorf("%s todo_list:\n%s", c.Who, out)
		}
	}
	if got := w.context(w.run(theirs)); strings.Contains(got, "PERSONAL-TODO-PRIVATE") || strings.Contains(got, "OWNER-NOTES-PRIVATE") ||
		strings.Contains(got, "LARK-UNREAD-PRIVATE") || strings.Contains(got, "CAL-PRIVATE") {
		t.Errorf("the visitor's scheduled run's context:\n%s", got)
	}
	if got := w.context(w.run(owners)); !strings.Contains(got, "PERSONAL-TODO-PRIVATE") {
		t.Errorf("the owner's scheduled run lost their to-dos:\n%s", got)
	}
}

// A visitor's full session keeps what it works with the owner's projects through, every tool it is offered runs for
// it, and the owner's Agent still reaches the owner's mail as the owner's.
func TestVisitorKeepsWhatItWorksWith(t *testing.T) {
	w := newVisitorWorld(t)
	full := w.on("full session", w.full, true)
	for _, c := range []struct{ tool, args, want string }{
		{"kb_get", `{"kind":"people","id":"p1"}`, "FACT-SHARED"}, {"kb_list", `{"kind":"docs"}`, "DOC-SHARED"},
		{"task_list", `{}`, "TODO-SHARED"}, {"task_get", `{"id":"todo_visitor"}`, "TODO-SHARED"}, {"todo_list", `{}`, "TODO-SHARED"},
		{"conversations_list", `{}`, ""}, {"conversation_read", `{"id":"owner-main","turns":2}`, "SHARED"},
		{"conversation_send", `{"id":"owner-main","text":"a status question"}`, ""}, {"agents_list", `{}`, ""},
		{"agent_read", `{"machine":"server","session_id":"agent-1","turns":2}`, "SHARED"},
		{larkxdm.ReplyTool, `{"request_id":"req_ou_full","text":"All good."}`, ""},
	} {
		if out, refused := full.Call(c.tool, c.args); refused || !strings.Contains(out, c.want) {
			t.Errorf("%s (refused %v): %s", c.tool, refused, out)
		}
	}
	works := append(slices.Clone(larkxdm.ReadOnlyToolNames), larkxdm.ReplyTool, "conversations_list", "conversation_read", "conversation_new",
		"conversation_send", "agent_start", "task_plan", "task_plan_withdraw", "schedule_followup", "list_followups", "cancel_followup", "expand_event")
	for _, name := range full.Tools() {
		if !slices.Contains(works, name) {
			continue // not one it works with (a tool a call would wait on, say)
		}
		if out, refused := full.Call(name, `{}`); refused && strings.Contains(out, "not available in a visitor's conversation") {
			t.Errorf("%s is offered but refused: %s", name, out)
		}
	}
	owner := w.on("owner's Agent", w.ownAgent, false)
	if out, refused := owner.Call("mail_list", `{}`); refused || w.ext.Last() != "mail_list owner=false main=true" {
		t.Errorf("the owner's Agent's mail_list = %s as %q", out, w.ext.Last())
	}
}
