//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func quietSessions() (main, chat, lead, health, run proto.Session) {
	main, chat = scopeSession("conv1", "Persona", ""), scopeSession("conv2", "Moving house", "")
	lead, health = scopeSession("conv_lead", "Home", ""), scopeSession("h0", "Sleep", identity.HealthDir("/home/owner"))
	main.Assistant, chat.Assistant, lead.Assistant, health.Assistant = true, true, true, true
	return main, chat, lead, health, scopeSession("s1", "Paperwork", "/home/owner/forms")
}

type quietTasks struct{ chat, main, led, health, ghost, own Todo }

func newQuietTasks(t *testing.T, e *todoEnv) quietTasks {
	t.Helper()
	ctx := context.Background()
	main, chat, lead, health, run := quietSessions()
	e.sessions("server", main, chat, lead, health, run)
	task := func(title, origin string) Todo {
		t.Helper()
		got, err := e.s.createTaskTodo(ctx, title, "", origin, "", "")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	q := quietTasks{chat: task("Book the movers", "conv2"), main: task("Renew the lease", "conv1"),
		led: task("Paint the hall", "conv1"), health: task("Book the sleep clinic", "h0"), ghost: task("Find the deeds", "ghost")}
	e.s.superviseTodo(ctx, q.led.ID, "conv_lead", nil, 0)
	q.own = e.create("Water the plants")
	return q
}

func extensionSees(t *testing.T, e *todoEnv, ids ...string) map[string]bool {
	t.Helper()
	w := e.doAs(roleExtension, "GET", "/api/v1/todos", "")
	if w.Code != http.StatusOK {
		t.Fatalf("an extension's list: %d %s", w.Code, w.Body)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		seen[id] = strings.Contains(w.Body.String(), id)
	}
	return seen
}

func wantUntold(t *testing.T, e *todoEnv, when, id string, words ...string) {
	t.Helper()
	for _, path := range []string{"/api/v1/todos/" + id, "/api/v1/todos/" + id + "/timeline"} {
		got := extensionDo(e, "GET", path, "")
		if got.Code != http.StatusServiceUnavailable || !strings.Contains(got.Body.String(), `"todo_not_told_yet"`) ||
			got.Header().Get("Retry-After") == "" {
			t.Errorf("%s: an extension's GET %s: %d %s (Retry-After %q), want 503 todo_not_told_yet with Retry-After",
				when, path, got.Code, got.Body, got.Header().Get("Retry-After"))
		}
		noneOf(t, when+": an extension's GET "+path, got.Body.Bytes(), words...)
	}
}

func wantShown(t *testing.T, e *todoEnv, when string, all []Todo, shown ...Todo) {
	t.Helper()
	ids := make([]string, len(all))
	for i, td := range all {
		ids[i] = td.ID
	}
	seen := extensionSees(t, e, ids...)
	for _, td := range all {
		want := false
		for _, s := range shown {
			want = want || s.ID == td.ID
		}
		if seen[td.ID] != want {
			t.Errorf("%s: an extension is shown %q: %v, want %v", when, td.Title, seen[td.ID], want)
		}
	}
}

func TestQuietConversationsTasksStayShown(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, database *db.DB) {
		q := newQuietTasks(t, e)
		all := []Todo{q.chat, q.main, q.led, q.health, q.ghost, q.own}
		wantShown(t, e, "all listed", all, q.chat, q.main, q.led, q.own)
		main, _, _, _, run := quietSessions()
		e.sessions("server", main, run)
		wantShown(t, e, "the chats quiet", all, q.chat, q.main, q.led, q.own)
		writes := []struct{ method, path, body string }{
			{"GET", "/api/v1/todos/" + q.chat.ID, ""},
			{"GET", "/api/v1/todos/" + q.led.ID, ""},
			{"PATCH", "/api/v1/todos/" + q.chat.ID, `{"notes":"two vans"}`},
			{"GET", "/api/v1/assistant/conversations/conv2/feed", ""},
			{"GET", "/api/v1/assistant/conversations/conv_lead/feed", ""},
		}
		if database != nil { // decisions are kept in the database only
			writes = append(writes, struct{ method, path, body string }{"POST", "/api/v1/todos/" + q.chat.ID + "/decisions", `{"question":"Which day?","choice":"Saturday"}`})
		}
		for _, w := range writes {
			if got := extensionDo(e, w.method, w.path, w.body); got.Code != http.StatusOK {
				t.Errorf("an extension's %s %s once its chat is quiet: %d %s", w.method, w.path, got.Code, got.Body)
			}
		}
		for _, path := range []string{"/api/v1/todos/" + q.health.ID,
			"/api/v1/assistant/conversations/h0/feed", "/api/v1/assistant/conversations/ghost/feed"} {
			if got := e.doAs(roleExtension, "GET", path, ""); got.Code != http.StatusNotFound {
				t.Errorf("an extension's GET %s: %d %s", path, got.Code, got.Body)
			}
		}
		wantUntold(t, e, "the chats quiet", q.ghost.ID, q.ghost.Title)
		e.sessions("server")
		wantShown(t, e, "nothing listed", all, q.chat, q.main, q.led, q.own)
		if database == nil {
			return
		}
		again := newTodoEnv(t, database)
		wantShown(t, again, "after a restart", all, q.chat, q.main, q.led, q.own)
	})
}

func TestQuietConversationsEventsAreTold(t *testing.T) {
	todoEventStores(t, func(t *testing.T, e *todoEventEnv, database *db.DB) {
		q := newQuietTasks(t, e.todoEnv)
		decide := func(td Todo, question, choice string) {
			t.Helper()
			if database != nil {
				e.must("POST", "/api/v1/todos/"+td.ID+"/decisions", `{"question":"`+question+`","choice":"`+choice+`"}`)
			}
		}
		told := func(when string, got []recordedKBEvent, want ...string) {
			t.Helper()
			var names []string
			for _, ev := range got {
				var p struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(ev.raw, &p)
				names = append(names, ev.name+" "+p.ID)
			}
			slices.Sort(names)
			want = slices.Sorted(slices.Values(want))
			if !slices.Equal(names, want) {
				t.Errorf("%s: told %v, want %v", when, names, want)
			}
		}
		changed := func(td Todo) string { return assistantwire.EventTodoChanged + " " + td.ID }
		decided := func(td Todo) []string {
			if database == nil {
				return nil
			}
			return []string{assistantwire.EventTodoDecision + " " + td.ID}
		}
		told("created, all listed", e.settle(), changed(q.chat), changed(q.main), changed(q.led), changed(q.own))
		main, _, _, _, run := quietSessions()
		e.sessions("server", main, run)
		e.must("PATCH", "/api/v1/todos/"+q.chat.ID, `{"title":"Book the movers for Saturday"}`)
		e.must("PATCH", "/api/v1/todos/"+q.led.ID, `{"title":"Paint the hall white"}`)
		e.must("PATCH", "/api/v1/todos/"+q.health.ID, `{"title":"Book the sleep clinic soon"}`)
		told("retitled once the chats are quiet", e.settle(), changed(q.chat), changed(q.led))
		decide(q.chat, "Which day?", "Saturday")
		told("a decision once its chat is quiet", e.told(), decided(q.chat)...)
		e.sessions("server")
		e.must("PATCH", "/api/v1/todos/"+q.main.ID, `{"title":"Renew the lease this week"}`)
		told("the main conversation's while nothing is listed", e.settle(), changed(q.main))
		e.must("PATCH", "/api/v1/todos/"+q.ghost.ID, `{"title":"Find the deeds today"}`)
		decide(q.ghost, "Which drawer?", "The top one")
		decide(q.health, "Which night?", "Friday")
		told("never listed", e.settle())
		e.clock.advance(todoRetryAfter)
		told("never listed, judged again", e.told())
		ghost := scopeSession("ghost", "Papers", "")
		ghost.Assistant = true
		e.sessions("server", ghost)
		e.clock.advance(todoRetryDelay(1))
		got := e.told()
		told("listed at last", got, append(decided(q.ghost), changed(q.ghost))...)
		for _, ev := range got {
			if ev.name != assistantwire.EventTodoChanged {
				continue
			}
			if c := changedOf(t, ev); c.What != assistantwire.TodoCreated || c.Title != "Find the deeds today" {
				t.Errorf("what waited: %+v", c)
			}
		}
		e.clock.advance(todoRetryMost)
		told("nothing more", e.told())
	})
}

func TestOutcomeLineWaitsForItsVerdict(t *testing.T) {
	for _, store := range []string{"memory", "store"} {
		for _, health := range []bool{false, true} {
			name := store + "/main space"
			if health {
				name = store + "/health space"
			}
			t.Run(name, func(t *testing.T) {
				var st Store
				if store == "store" {
					st = todoTestDB(t)
				}
				s, f, todo := outcomeEnv(t, st, outcomeReply)
				timers := fakeOutcomeTimers(s)
				f.setSessions("server") // conv1, never noted, no longer listed
				if v := s.todoVerdicts(context.Background(), []string{todo.ID}, nil, nil)[todo.ID]; v != todoUntold {
					t.Fatalf("the task's verdict: %d, want untold", v)
				}
				f.outcome = `{"outcome":"修好登录页横屏崩溃，PR 已合并","links":["https://github.com/o/weather/pull/12"]}`
				s.recordTaskOutcome(todo, time.Now().UTC())
				timeline := func() []string { return kbEng(t, s).Store.Log("天气-app", 10) }
				if log := timeline(); len(log) != 0 {
					t.Fatalf("the project's timeline while the verdict cannot be told: %q", log)
				}
				if n := timers.fire(); n != 1 || len(timeline()) != 0 {
					t.Fatalf("judged again while still untold: %d judgements, timeline %q", n, timeline())
				}
				conv1 := proto.Session{SessionID: "conv1", Title: "Persona", Assistant: true}
				if health {
					conv1.Cwd, conv1.Space = identity.HealthDir("/home/owner"), SpaceHealth
				}
				f.setSessions("server", conv1) // listed again, as the backfill asks
				if n := timers.fire(); n != 1 {
					t.Fatalf("judgements once told: %d, want 1", n)
				}
				log := timeline()
				if health {
					if len(log) != 0 {
						t.Fatalf("the project's timeline once the task is told the health space's: %q", log)
					}
				} else if len(log) != 1 || !strings.Contains(log[0], "修好登录页横屏崩溃") {
					t.Fatalf("the project's timeline once the task is told outside the space: %q", log)
				}
				if n := timers.fire(); n != 0 {
					t.Fatalf("still judged again after it was told: %d", n)
				}
			})
		}
	}
}

// A health conversation that wrote to a task's run (a routed item in its feed), quiet since before the manager noted
// spaces, is neither the task's origin nor its supervisor: the backfill still has its computer list it, so the task's
// verdict is told the health space's, and its outcome line, held while untold, is never written where kb.read reads it.
func TestOutcomeLineOfAQuietHealthFeedConversation(t *testing.T) {
	database := todoTestDB(t)
	e := projectEnv(t, database)
	timers := fakeOutcomeTimers(e.s)
	ctx := context.Background()
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })
	main, h1 := scopeSession("conv1", "Persona", ""), scopeSession("h1", "Heart", identity.HealthDir("/home/owner"))
	main.Assistant, h1.Assistant = true, true
	run := scopeSession("s2", "Charts", "/home/owner/charts")
	run.LastText = "Charted the resting heart rate against the new dose"
	e.sessions("server", main, run) // h1 is quiet past a week, and was never noted
	task, err := e.s.createTaskTodo(ctx, "Chart the readings", "", "conv1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	e.must("PUT", "/api/v1/todos/"+task.ID+"/agents/server/s2", "")
	e.must("PATCH", "/api/v1/todos/"+task.ID, `{"project":"诊断能力"}`)
	if _, err := e.s.appendFeedAt(ctx, "h1", feedRouted, task.ID, map[string]string{"text": "Resting heart rate was 48",
		"machine_id": "server", "session_id": "s2"}, time.Now().UTC().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	e.must("PATCH", "/api/v1/todos/"+task.ID, `{"done":true}`)
	e.s.tasks.outcomeRuns.Wait()
	if log := kbEng(t, e.s).Store.Log("诊断能力", 10); len(log) != 0 {
		t.Fatalf("the project's timeline while h1 cannot be told: %q", log)
	}
	if keep := e.s.profile(ctx, []TaskView{}, &TodoReport{}).Keep; !slices.Contains(keep, SessionRef{MachineID: "server", SessionID: "h1"}) {
		t.Fatalf("kept %v, want h1 listed for its space to be noted", keep)
	}
	e.sessions("server", main, run, h1) // listed as kept
	e.sessions("server", main, run)     // quiet again
	timers.fire()
	if log := kbEng(t, e.s).Store.Log("诊断能力", 10); len(log) != 0 {
		t.Fatalf("the project's timeline once h1 is told the health space's: %q", log)
	}
	if v := e.s.todoVerdicts(ctx, []string{task.ID}, nil, nil)[task.ID]; v != todoHidden {
		t.Fatalf("the task's verdict: %d, want hidden", v)
	}
}

// A conversation noted in the health space on any computer is told so wherever else it is noted or listed outside it,
// and so is one listed in the space after it was noted outside it: on the store, a note outside the space is read back
// rather than taken as it was written (convSpaceBook).
func TestConversationSpaceHealthNoteWins(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, database *db.DB) {
		ctx := context.Background()
		e.s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "laptop", SessionID: "x", Space: SpaceHealth}})
		chat := scopeSession("x", "Sleep", "")
		chat.Assistant = true
		e.sessions("server", chat) // listed outside the space on the assistant's computer
		moved := scopeSession("y", "Moving house", "")
		moved.Assistant = true
		e.sessions("server", chat, moved)
		if got := e.s.conversationSpaces(ctx, []string{"y"})["y"]; !got.known || got.space != "" {
			t.Fatalf("y listed outside the space: %+v", got)
		}
		moved.Space = SpaceHealth
		e.sessions("server", chat, moved)
		e.sessions("server")
		got := e.s.conversationSpaces(ctx, []string{"x", "y"})
		for _, id := range []string{"x", "y"} {
			if !got[id].known || got[id].space != SpaceHealth {
				t.Errorf("%s: %+v, want the health space", id, got[id])
			}
		}
		if database == nil {
			return
		}
		// The manager starts again, and its computer lists x outside the space first.
		again := newTodoEnv(t, database)
		again.sessions("server", chat)
		got = again.s.conversationSpaces(ctx, []string{"x", "y"})
		for _, id := range []string{"x", "y"} {
			if !got[id].known || got[id].space != SpaceHealth {
				t.Errorf("after a restart, %s: %+v, want the health space", id, got[id])
			}
		}
	})
}

// Composite hand-off refs read notes by exact (machine,session) pair (#34745): a health note blocks with an
// empty/out-of-track leader dir (server/a), and the same id on another machine never crosses (box/b hidden, server/b open).
func TestConversationSpaceHandoffNotedRef(t *testing.T) {
	e := newTodoEnv(t, nil)
	ctx := context.Background()
	e.s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "server", SessionID: "a", Space: SpaceHealth}, {MachineID: "box", SessionID: "b", Space: SpaceHealth}})
	at := time.Now().UTC()
	e.s.todos.todos = map[string]*Todo{
		"server/a": {ID: "server/a", CreatedAt: at, UpdatedAt: at, Agents: []TodoAgent{{MachineID: "server", SessionID: "a", Cwd: "/home/owner/code/app", Source: sourceLeader}}},
		"server/b": {ID: "server/b", CreatedAt: at, UpdatedAt: at, Agents: []TodoAgent{{MachineID: "server", SessionID: "b", Cwd: "/home/owner/code/app", Source: sourceLeader}}},
	}
	got := e.s.unshownConversations(ctx, []string{"server/a", "box/b", "server/b"})
	if !got["server/a"] || !got["box/b"] || got["server/b"] {
		t.Fatalf("exact-pair health note must block only its machine: %v", got)
	}
}

// backfillTimers is a clock the test moves for s's backfill (conversation_space_backfill.go), and its checks, which the
// test runs.
type backfillTimers struct {
	mu  sync.Mutex
	now time.Time
	due []func()
}

func fakeBackfill(s *Service) *backfillTimers {
	c := &backfillTimers{now: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)}
	b := &s.spaceFill
	b.mu.Lock()
	b.clock = func() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
	b.after = func(_ time.Duration, f func()) { c.mu.Lock(); c.due = append(c.due, f); c.mu.Unlock() }
	b.mu.Unlock()
	return c
}
func (c *backfillTimers) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}
func (c *backfillTimers) fire() {
	c.mu.Lock()
	due := c.due
	c.due = nil
	c.mu.Unlock()
	for _, f := range due {
		f()
	}
}

func keeps(t *testing.T, s *Service, ids ...string) map[string]bool {
	t.Helper()
	s.profile(context.Background(), []TaskView{}, &TodoReport{})
	waitFor(t, "the backfill's read of the to-dos", s.spaceBackfillScanIdle)
	p := s.profile(context.Background(), []TaskView{}, &TodoReport{})
	if p == nil {
		t.Fatal("no profile")
	}
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = slices.Contains(p.Keep, SessionRef{MachineID: "server", SessionID: id})
	}
	return out
}

// The backfill keeps a never-noted quiet chat listed until its space is noted; a transcript that is gone is given up
// only while its computer is on and stays hidden. Store scans read to-dos on manager start; memory uses the verdict.
func TestNeverNotedConversationsAreListedUntilNoted(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, database *db.DB) {
		ctx := context.Background()
		clock := fakeBackfill(e.s)
		setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })
		main, old := scopeSession("conv1", "Persona", ""), scopeSession("conv_old", "Moving house", "")
		main.Assistant, old.Assistant = true, true
		e.sessions("server", main) // conv_old and conv_gone are never listed: quiet since before the upgrade
		task := func(title, origin string) Todo {
			t.Helper()
			got, err := e.s.createTaskTodo(ctx, title, "", origin, "", "")
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		done, open, gone := task("Book the movers", "conv_old"), task("Renew the lease", "conv_old"), task("Find the deeds", "conv_gone")
		fromMain := task("Water the plants", "conv1")
		e.must("PATCH", "/api/v1/todos/"+done.ID, `{"done":true}`)
		e.must("PATCH", "/api/v1/todos/"+gone.ID, `{"done":true}`)
		// A done task of the main conversation another quiet chat wrote to (its history).
		told := task("Pay the deposit", "conv1")
		if _, err := e.s.appendFeedAt(ctx, "conv_told", feedRouted, told.ID, map[string]string{"text": "Paid by card"},
			time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		e.must("PATCH", "/api/v1/todos/"+told.ID, `{"done":true}`)
		all := []Todo{done, open, gone, fromMain, told}
		quiet := []string{"conv_old", "conv_gone", "conv_told"}
		if database != nil { // the manager starts again: it reads the to-dos for the conversations never noted
			e = newTodoEnv(t, database)
			clock = fakeBackfill(e.s)
			e.sessions("server", main)
			if got := keeps(t, e.s, quiet...); !got["conv_old"] || !got["conv_gone"] || !got["conv_told"] {
				t.Fatalf("kept once the to-dos are read: %v", got)
			}
		}
		wantShown(t, e, "never noted", all, fromMain)
		if got := keeps(t, e.s, append(quiet, "conv1")...); !got["conv_old"] || !got["conv_gone"] || !got["conv_told"] || !got["conv1"] {
			t.Fatalf("kept: %v", got)
		}
		// The computer lists what is kept: conv_old's and conv_told's transcripts are there, conv_gone's is not.
		toldChat := scopeSession("conv_told", "Deposit", "")
		toldChat.Assistant = true
		e.sessions("server", main, old, toldChat)
		if got := keeps(t, e.s, quiet...); got["conv_old"] || got["conv_told"] || !got["conv_gone"] {
			t.Fatalf("kept once conv_old and conv_told are noted: %v", got)
		}
		e.sessions("server", main) // and leaves them out again
		wantShown(t, e, "noted", all, done, open, fromMain, told)
		for _, path := range []string{"/api/v1/todos/" + done.ID, "/api/v1/todos/" + open.ID,
			"/api/v1/assistant/conversations/conv_old/feed"} {
			if got := e.doAs(roleExtension, "GET", path, ""); got.Code != http.StatusOK {
				t.Errorf("an extension's GET %s once conv_old is noted: %d %s", path, got.Code, got.Body)
			}
		}
		// conv_gone is kept while the computer is off, however long.
		e.f.mu.Lock()
		e.f.down = map[string]bool{"server": true}
		e.f.mu.Unlock()
		clock.advance(spaceBackfillWait)
		clock.fire()
		if got := keeps(t, e.s, "conv_gone"); !got["conv_gone"] {
			t.Fatal("conv_gone given up while the computer is off")
		}
		e.f.mu.Lock()
		e.f.down = nil
		e.f.mu.Unlock()
		clock.advance(spaceBackfillWait / 2)
		clock.fire()
		if got := keeps(t, e.s, "conv_gone"); !got["conv_gone"] {
			t.Fatal("conv_gone given up before it was kept spaceBackfillWait with the computer on")
		}
		clock.advance(spaceBackfillWait / 2)
		clock.fire()
		if got := keeps(t, e.s, "conv_gone"); got["conv_gone"] {
			t.Fatal("conv_gone still kept once given up")
		}
		wantShown(t, e, "conv_gone given up", all, done, open, fromMain, told)
		if got := keeps(t, e.s, "conv_gone"); got["conv_gone"] {
			t.Fatal("conv_gone taken up again by the verdict that could not tell it")
		}
		if database == nil {
			return
		}
		// A redeploy does not keep it again, by the scan or by a verdict; a week later one does.
		again := newTodoEnv(t, database)
		fakeBackfill(again.s)
		again.sessions("server", main)
		wantShown(t, again, "conv_gone given up, after a restart", all, done, open, fromMain, told)
		if got := keeps(t, again.s, "conv_gone"); got["conv_gone"] {
			t.Fatal("conv_gone kept again after a restart")
		}
		later := newTodoEnv(t, database)
		fakeBackfill(later.s).advance(spaceBackfillRetry + 2*spaceBackfillWait)
		later.sessions("server", main)
		if got := keeps(t, later.s, "conv_gone"); !got["conv_gone"] {
			t.Fatal("conv_gone not kept again a week after it was given up")
		}
	})
}

// The backfill keeps at most a batch at a time, and fills it again as the conversations in it are noted; a task
// leader's agent that supervises an open task is kept on its own computer, and a conversation already noted is not.
func TestSpaceBackfillBatches(t *testing.T) {
	e := newTodoEnv(t, nil)
	ctx := context.Background()
	fakeBackfill(e.s)
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })
	noted := scopeSession("conv_noted", "Noted", "")
	noted.Assistant = true
	e.sessions("server", noted)
	var ids []string
	for i := range spaceBackfillBatch + 5 {
		id := fmt.Sprintf("conv_%03d", i)
		ids = append(ids, id)
		if _, err := e.s.createTaskTodo(ctx, "Task "+id, "", id, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	led, err := e.s.createTaskTodo(ctx, "Fix the gate", "", "conv_noted", "", "")
	if err != nil {
		t.Fatal(err)
	}
	e.s.superviseTodo(ctx, led.ID, "laptop/lead1", nil, 0)
	waitFor(t, "the backfill's read of the to-dos", e.s.spaceBackfillScanIdle)
	e.doAs(roleExtension, "GET", "/api/v1/todos", "") // in memory, the verdicts that could not tell them take them up
	kept := e.s.spaceBackfillKept()
	if len(kept) != spaceBackfillBatch || slices.Contains(kept, "conv_noted") {
		t.Fatalf("kept %d: %v", len(kept), kept)
	}
	p := e.s.profile(ctx, []TaskView{}, &TodoReport{})
	if !slices.Contains(p.Keep, SessionRef{MachineID: "laptop", SessionID: "lead1"}) {
		t.Fatalf("the leader's agent is not kept: %v", p.Keep)
	}
	var listed []proto.Session
	for _, id := range kept {
		c := scopeSession(id, "Chat", "")
		c.Assistant = true
		listed = append(listed, c)
	}
	e.sessions("server", listed...)
	rest := e.s.spaceBackfillKept()
	if len(rest) != 5 || slices.ContainsFunc(rest, func(id string) bool { return slices.Contains(kept, id) }) {
		t.Fatalf("kept once the first batch is noted: %v", rest)
	}
}

// A forged terminal row cannot tell a never-noted Health chat's space or expose its words; the real Space row still
// hides it. Until noted, routes answer 503 rather than "does not exist"; afterward the verdict stays hidden.
func TestNeverNotedChatIsNotToldByASessionUnderItsID(t *testing.T) {
	const title, reply = "Book the sleep clinic", "Booked the sleep clinic for Tuesday 9:00 after the new dose"
	projectStores(t, func(t *testing.T, e *todoEnv) {
		ctx := context.Background()
		timers := fakeOutcomeTimers(e.s)
		setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })
		main := scopeSession("conv1", "Persona", "")
		main.Assistant = true
		run := scopeSession("s2", "Clinic booking", "/home/owner/errands")
		run.LastText = reply
		e.sessions("server", main) // h0, the health chat that opened the task, is quiet since before the notes
		e.sessions("box", run)
		task, err := e.s.createTaskTodo(ctx, title, "", "h0", "", "")
		if err != nil {
			t.Fatal(err)
		}
		e.must("PUT", "/api/v1/todos/"+task.ID+"/agents/box/s2", "")
		e.must("PATCH", "/api/v1/todos/"+task.ID, `{"project":"诊断能力"}`)
		forged := scopeSession("h0", "hi", "/home/owner/errands")
		forged.PaneID, forged.Launcher = "w7:p1", "claude"
		e.sessions("server", main, forged)
		hidden := func(when string, untold bool) {
			t.Helper()
			if untold {
				wantUntold(t, e, when, task.ID, title, reply)
			} else {
				for _, path := range []string{"/api/v1/todos/" + task.ID, "/api/v1/todos/" + task.ID + "/timeline"} {
					if got := extensionDo(e, "GET", path, ""); got.Code != http.StatusNotFound {
						t.Errorf("%s: an extension's GET %s: %d %s", when, path, got.Code, got.Body)
					}
				}
			}
			noneOf(t, when+": an extension's GET /api/v1/todos", extensionDo(e, "GET", "/api/v1/todos", "").Body.Bytes(), title)
			noneOf(t, when+": the project's timeline", []byte(strings.Join(kbEng(t, e.s).Store.Log("诊断能力", 20), "\n")), title, reply)
		}
		hidden("a terminal's session under h0's id", true)
		e.must("PATCH", "/api/v1/todos/"+task.ID, `{"done":true}`)
		e.s.tasks.outcomeRuns.Wait()
		timers.fire()
		hidden("closed, its outcome line judged again", true)
		h0 := scopeSession("h0", "Sleep", identity.HealthDir("/home/owner"))
		h0.Assistant = true
		e.sessions("server", main, forged, h0) // the chat's own row, in the space, as the backfill asks
		waitFor(t, "the note written", e.s.listedSpacesWritten)
		timers.fire()
		hidden("h0 listed in the space", false)
		if v := e.s.todoVerdicts(ctx, []string{task.ID}, nil, nil)[task.ID]; v != todoHidden {
			t.Fatalf("the task's verdict: %d, want hidden", v)
		}
	})
}

// #12216 item 11: a never-noted chat cannot be told as default/non-hidden space by an assistant row
// another computer lists under its id, nor via a backfilled origin from that computer. A start-time
// origin (originSet) on another computer still works, and a strict/hidden space from any computer still hides.
func TestNeverNotedChatIsNotToldByAnotherComputersAssistantRow(t *testing.T) {
	const title = "Book the sleep clinic"
	todoStores(t, func(t *testing.T, e *todoEnv, _ *db.DB) {
		ctx := context.Background()
		setSettings(t, e.s, func(v *Settings) { v.Main, v.MachineID = "conv1", "server" })
		main := scopeSession("conv1", "Persona", "")
		main.Assistant = true
		e.sessions("server", main)
		task, err := e.s.createTaskTodo(ctx, title, "", "h0", "", "")
		if err != nil {
			t.Fatal(err)
		}
		farTask, err := e.s.createTaskTodo(ctx, "Order the prints", "", "conv_far", "", "")
		if err != nil {
			t.Fatal(err)
		}
		e.s.originSet(ctx, "studio", "conv_far", OriginLarkAgent, "", "")
		// An unrelated computer lists an assistant row with default space "" under h0's id,
		// and even runs origin backfill on its list.
		spoof := scopeSession("h0", "Not health", "")
		spoof.Assistant = true
		e.sessions("other", spoof)
		if _, err := e.s.backfillOrigins(ctx, "other", []proto.Session{spoof}, false); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "listed spaces settled", e.s.listedSpacesWritten)
		if got := e.s.conversationSpaces(ctx, []string{"h0"})["h0"]; got.known {
			t.Fatalf("unrelated computer told h0's default space: %+v", got)
		}
		wantUntold(t, e, "other computer listed assistant row for h0", task.ID, title)
		noneOf(t, "other computer listed assistant row for h0", extensionDo(e, "GET", "/api/v1/todos", "").Body.Bytes(), title)
		// A legitimate start-time origin computer (studio) still tells its conversation's default space.
		far := scopeSession("conv_far", "Prints", "")
		far.Assistant = true
		e.sessions("studio", far)
		waitFor(t, "studio space noted", e.s.listedSpacesWritten)
		if got := e.s.conversationSpaces(ctx, []string{"conv_far"})["conv_far"]; !got.known || got.space != "" {
			t.Fatalf("origin computer did not tell conv_far: %+v", got)
		}
		if w := extensionDo(e, "GET", "/api/v1/todos/"+farTask.ID, ""); w.Code != http.StatusOK {
			t.Fatalf("farTask on origin computer: %d %s", w.Code, w.Body)
		}
		// Any computer listing a strict/hidden space still hides h0 (fail-closed).
		strict := scopeSession("h0", "Sleep", identity.HealthDir("/home/owner"))
		strict.Assistant = true
		e.sessions("other", strict)
		waitFor(t, "strict space noted", e.s.listedSpacesWritten)
		if v := e.s.todoVerdicts(ctx, []string{task.ID}, nil, nil)[task.ID]; v != todoHidden {
			t.Fatalf("h0 after strict space note: verdict %d, want hidden", v)
		}
		if w := extensionDo(e, "GET", "/api/v1/todos/"+task.ID, ""); w.Code != http.StatusNotFound {
			t.Fatalf("h0 after strict space note: %d %s", w.Code, w.Body)
		}
		// A handoff ref is machine/session: a same-id visible chat must not mask another machine's hidden one (P1 #35958).
		e.sessions("server", scopeSession("shared", "Visible", ""))
		e.sessions("box", scopeSession("shared", "Health", identity.HealthDir("/home/owner")))
		if got := e.s.unshownConversations(ctx, []string{"server/shared", "box/shared"}); got["server/shared"] || !got["box/shared"] {
			t.Fatalf("composite refs must resolve on their own machine: %v", got)
		}
	})
}

func TestDeletedConversationLookupUsesOriginMachine(t *testing.T) {
	ctx := context.Background()
	database := todoTestDB(t)
	e := newTodoEnv(t, database)
	setSettings(t, e.s, func(v *Settings) { v.MachineID, v.Main = "server", "conv1" })
	row := func(machine, id, space string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"machine_id":%q,"session_id":%q,"space":%q}`, machine, id, space))
	}
	for _, id := range []string{"conv_gone", "conv_backfill_gone"} {
		e.s.originSet(ctx, "studio", id, OriginLarkAgent, "", "")
		if err := database.PutConversationDeletion(ctx, "studio", id, row("studio", id, "qa-notes")); err != nil {
			t.Fatal(err)
		}
	}
	// A different primary tombstone must not answer for a conversation routed to its origin computer.
	if err := database.PutConversationDeletion(ctx, "server", "conv_gone", row("server", "conv_gone", "qa-other")); err != nil {
		t.Fatal(err)
	}
	got := e.s.conversationSpaces(ctx, []string{"conv_gone"})["conv_gone"]
	if !got.known || got.space != "qa-notes" {
		t.Fatalf("realtime deletion lookup = %+v, want the origin tombstone in qa-notes", got)
	}
	if _, err := e.s.createTaskTodo(ctx, "Synthetic deleted origin", "", "conv_backfill_gone", "", ""); err != nil {
		t.Fatal(err)
	}
	e.s.spaceBackfillScan(ctx, e.s.settings(ctx))
	e.s.waitSpaceBackfillScan()
	b := &e.s.spaceFill
	b.mu.Lock()
	state := b.state["conv_backfill_gone"]
	b.mu.Unlock()
	if state != 0 || slices.Contains(e.s.spaceBackfillKept(), "conv_backfill_gone") {
		t.Fatalf("backfill took a conversation whose origin tombstone exists: state=%d", state)
	}
}

// The backfill of the spaces of conversations never noted (conversation_space_backfill.go, #10941) as the owner meets
// it: its read of every to-do's conversations holds up no write of the owner's, and a conversation is given up as
// gone only once every computer that may have its transcript was on and listed it not. The names are made up.

// heldFeedStore is the store with its read of the to-dos' history held (a busy or locked database) while held is set:
// the read waits for release, whatever its caller's deadline, and says when it is waiting (entered) and when it has
// answered (answered).
type heldFeedStore struct {
	Store    *repositorystore.Store
	held     atomic.Bool
	entered  chan struct{}
	release  chan struct{}
	answered chan struct{}
	once     sync.Once
	done     sync.Once
}

func newHeldFeedStore(database *db.DB) *heldFeedStore {
	return &heldFeedStore{Store: repositorystore.New(database), entered: make(chan struct{}), release: make(chan struct{}),
		answered: make(chan struct{})}
}
func (s *heldFeedStore) FeedConversations(ctx context.Context, refs, kinds []string) (map[string][]string, error) {
	if s.held.Load() {
		s.once.Do(func() { close(s.entered) })
		<-s.release
		s.done.Do(func() { close(s.answered) })
	}
	return s.Store.FeedConversations(ctx, refs, kinds)
}

// The regression check of the backfill, its latency: after a restart the first profile used to read every to-do's
// conversations from the store inline, while publish held its lock, so every owner's write that publishes (a to-do's
// rename, close or delete, an archive, a new chat) and the first snapshot waited for that read, up to its 5 s bound,
// and again a minute later while the read kept failing. Now the read is on its own: with it held, every one of them
// answers, and once it answers the conversation it found is kept in the next snapshot.
func TestSpaceBackfillReadHoldsUpNoOwnerWrite(t *testing.T) {
	database := todoTestDB(t)
	ctx := context.Background()
	e := newTodoEnv(t, database)
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })
	main, side := scopeSession("conv1", "Persona", ""), scopeSession("conv_side", "Weekend", "")
	main.Assistant, side.Assistant = true, true
	e.sessions("server", main, side)
	if _, err := e.s.createTaskTodo(ctx, "Book the movers", "", "conv_quiet", "", ""); err != nil {
		t.Fatal(err) // conv_quiet is never listed: quiet since before the manager noted spaces
	}
	renamed, closed, deleted := e.create("Water the plants"), e.create("Pay the rent"), e.create("Call the bank")
	// The manager starts again on a store whose read of the to-dos' history does not answer.
	st := newHeldFeedStore(database)
	st.held.Store(true)
	t.Cleanup(func() { closeOnce(st.release) })
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, overrideRepos(st.Store, st))
	clock := fakeBackfill(s)
	e = &todoEnv{t: t, s: s, f: f}
	answers := func(what string, fn func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { defer close(done); fn() }()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatalf("%s waits for the backfill's read of the to-dos", what)
		}
		select {
		case <-st.answered:
			t.Fatalf("%s answered only once the backfill's read did", what)
		default:
		}
	}
	answers("the first snapshot", func() { s.publish(ctx) })
	select {
	case <-st.entered:
	case <-time.After(20 * time.Second):
		t.Fatal("the first snapshot did not set the backfill's read off")
	}
	answers("a computer's list", func() { e.sessions("server", main, side) })
	status := map[string]int{}
	answers("a rename", func() {
		status["rename"] = e.do("PATCH", "/api/v1/todos/"+renamed.ID, `{"title":"Water the ferns"}`).Code
	})
	answers("a close", func() { status["close"] = e.do("PATCH", "/api/v1/todos/"+closed.ID, `{"done":true}`).Code })
	answers("a delete", func() { status["delete"] = e.do("DELETE", "/api/v1/todos/"+deleted.ID, "").Code })
	answers("an archive", func() {
		status["archive"] = e.do("POST", "/api/v1/assistant/conversations/conv_side/archive", "").Code
	})
	answers("a new chat", func() {
		status["new chat"] = appRequest(t, s, "POST", "/api/v1/assistant/conversations", `{"prompt":"plan the trip"}`, "en").Code
	})
	answers("the snapshot a minute later", func() {
		clock.advance(spaceBackfillRescan)
		s.publish(ctx)
	})
	for what, code := range status {
		if code >= http.StatusBadRequest {
			t.Errorf("%s: %d", what, code)
		}
	}
	if got := s.spaceBackfillKept(); len(got) != 0 {
		t.Fatalf("kept before the read answered: %v", got)
	}
	// The read answers: what it found is kept, and the hub is told.
	closeOnce(st.release)
	waitFor(t, "the backfill's read of the to-dos", s.spaceBackfillScanIdle)
	waitFor(t, "conv_quiet kept in a snapshot", func() bool {
		p := f.lastSnapshot().Profile
		return p != nil && slices.Contains(p.Keep, SessionRef{MachineID: "server", SessionID: "conv_quiet"})
	})
}

// closeOnce closes c unless it is closed.
func closeOnce(c chan struct{}) {
	select {
	case <-c:
	default:
		close(c)
	}
}

// keptOn says whether the profile has machine list conversation id however quiet.
func keptOn(t *testing.T, s *Service, machine, id string) bool {
	t.Helper()
	p := s.profile(context.Background(), []TaskView{}, &TodoReport{})
	if p == nil {
		t.Fatal("no profile")
	}
	return slices.Contains(p.Keep, SessionRef{MachineID: machine, SessionID: id})
}

// givenUp says whether the setting keeps conversation id as given up (false in memory).
func givenUp(t *testing.T, database *db.DB, id string) bool {
	t.Helper()
	if database == nil {
		return false
	}
	gone := map[string]time.Time{}
	if _, err := database.Setting(context.Background(), spaceBackfillGoneKey, &gone); err != nil {
		t.Fatal(err)
	}
	_, ok := gone[id]
	return ok
}

// The regression check of the backfill's give-up, a former computer: the main conversation moved off a laptop, whose
// old chats' transcripts are there. While the laptop is asleep and the assistant's computer on, a chat of its was given
// up after three minutes as if its transcript were gone, kept so for a week across restarts, and its to-do hidden from
// extensions though the laptop, once back, has it. Now it waits for the laptop (not kept meanwhile, the batch going
// on), is kept on it again once every computer is on, and is noted when the laptop lists it; one the laptop does not
// list is given up only once every computer was on for the whole wait.
func TestSpaceBackfillWaitsForAComputerThatIsOff(t *testing.T) {
	todoStores(t, func(t *testing.T, e *todoEnv, database *db.DB) {
		ctx := context.Background()
		start := func(e *todoEnv) *backfillTimers {
			clock := fakeBackfill(e.s)
			setSettings(t, e.s, func(v *Settings) {
				v.Main = "conv1"
				v.Former = []FormerMain{{MachineID: "laptop", SessionID: "conv_laptop_main", Until: time.Now().Add(-30 * 24 * time.Hour)}}
			})
			return clock
		}
		clock := start(e)
		main := scopeSession("conv1", "Persona", "")
		main.Assistant = true
		e.sessions("server", main)
		e.sessions("laptop") // the laptop lists none of its old chats: they are quiet
		passport, err := e.s.createTaskTodo(ctx, "Renew the passport", "", "conv_on_laptop", "", "")
		if err != nil {
			t.Fatal(err)
		}
		deeds, err := e.s.createTaskTodo(ctx, "Find the deeds", "", "conv_gone", "", "")
		if err != nil {
			t.Fatal(err)
		}
		all := []Todo{passport, deeds}
		if database != nil { // the manager starts again: its read of the to-dos takes them up
			e = newTodoEnv(t, database)
			clock = start(e)
			e.sessions("server", main)
			e.sessions("laptop")
		}
		wantShown(t, e, "never noted", all)
		if got := keeps(t, e.s, "conv_on_laptop", "conv_gone"); !got["conv_on_laptop"] || !got["conv_gone"] {
			t.Fatalf("kept on the assistant's computer: %v", got)
		}
		if !keptOn(t, e.s, "laptop", "conv_on_laptop") || !keptOn(t, e.s, "laptop", "conv_gone") {
			t.Fatal("not kept on the former computer")
		}
		// The laptop sleeps for far longer than the wait: nothing is given up, and nothing is kept meanwhile.
		e.f.mu.Lock()
		e.f.down = map[string]bool{"laptop": true}
		e.f.mu.Unlock()
		for range 20 {
			clock.advance(spaceBackfillWait)
			clock.fire()
		}
		for _, id := range []string{"conv_on_laptop", "conv_gone"} {
			if givenUp(t, database, id) {
				t.Fatalf("%s given up while the laptop is off", id)
			}
			if keptOn(t, e.s, "laptop", id) || keptOn(t, e.s, "server", id) {
				t.Fatalf("%s still kept once it waits for the laptop", id)
			}
		}
		wantShown(t, e, "waiting for the laptop", all)
		// The laptop wakes: both are kept on it again, and it lists the one it has.
		e.f.mu.Lock()
		e.f.down = nil
		e.f.mu.Unlock()
		clock.advance(spaceBackfillTick)
		clock.fire()
		if !keptOn(t, e.s, "laptop", "conv_on_laptop") || !keptOn(t, e.s, "laptop", "conv_gone") {
			t.Fatal("not kept on the laptop once it is back")
		}
		old := scopeSession("conv_on_laptop", "Passport", "")
		old.Assistant = true
		e.sessions("laptop", old)
		e.sessions("laptop") // and leaves it out again
		wantShown(t, e, "conv_on_laptop noted", all, passport)
		if keptOn(t, e.s, "laptop", "conv_on_laptop") {
			t.Fatal("conv_on_laptop still kept once noted")
		}
		// conv_gone is on no computer: given up once every one was on for the whole wait, not before.
		clock.advance(spaceBackfillWait / 2)
		clock.fire()
		if !keptOn(t, e.s, "laptop", "conv_gone") || givenUp(t, database, "conv_gone") {
			t.Fatal("conv_gone given up before every computer was on for the whole wait")
		}
		clock.advance(spaceBackfillWait / 2)
		clock.fire()
		if keptOn(t, e.s, "laptop", "conv_gone") || database != nil && !givenUp(t, database, "conv_gone") {
			t.Fatal("conv_gone not given up once every computer was on for the whole wait")
		}
		if givenUp(t, database, "conv_on_laptop") {
			t.Fatal("conv_on_laptop given up")
		}
		wantShown(t, e, "conv_gone given up", all, passport)
		if database == nil {
			return
		}
		again := newTodoEnv(t, database)
		start(again)
		again.sessions("server", main)
		wantShown(t, again, "after a restart", all, passport)
	})
}

// noteFailingStore is the store with the writes of the conversations' spaces refused while fail is set.
type noteFailingStore struct {
	Store *repositorystore.Store
	fail  atomic.Bool
}

func (s *noteFailingStore) NoteConversationSpaces(ctx context.Context, rows []db.ConversationSpace) error {
	if s.fail.Load() {
		return errors.New("the database refuses writes")
	}
	return s.Store.NoteConversationSpaces(ctx, rows)
}

// The regression check of the backfill's give-up, a failed write: a chat the computer listed while the spaces could not
// be written for longer than the wait was given up as if its transcript were gone, and once the computer no longer
// listed it its to-do was hidden from extensions for a week, though the database was back. Now a chat a computer
// listed is never given up: it stays kept, so the computer lists it again and its note is written once the database
// takes it.
func TestSpaceBackfillNeverGivesUpAListedChat(t *testing.T) {
	database := todoTestDB(t)
	ctx := context.Background()
	e := newTodoEnv(t, database)
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })
	main := scopeSession("conv1", "Persona", "")
	main.Assistant = true
	e.sessions("server", main)
	todo, err := e.s.createTaskTodo(ctx, "Book the flights", "", "conv_trip", "", "")
	if err != nil {
		t.Fatal(err)
	}
	st := &noteFailingStore{Store: repositorystore.New(database)}
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, overrideRepos(st.Store, st)) // the manager starts again
	clock := fakeBackfill(s)
	e = &todoEnv{t: t, s: s, f: f}
	e.sessions("server", main)
	if got := keeps(t, s, "conv_trip"); !got["conv_trip"] {
		t.Fatalf("conv_trip not kept: %v", got)
	}
	trip := scopeSession("conv_trip", "Trip", "")
	trip.Assistant = true
	st.fail.Store(true)
	e.sessions("server", main, trip) // listed, its note not written
	wantShown(t, e, "listed", []Todo{todo}, todo)
	for range 4 {
		clock.advance(spaceBackfillWait)
		clock.fire()
	}
	if !keeps(t, s, "conv_trip")["conv_trip"] || givenUp(t, database, "conv_trip") {
		t.Fatal("conv_trip given up though the computer listed it")
	}
	st.fail.Store(false)
	e.sessions("server", main, trip) // the computer lists what it is kept to: the note is written
	if keeps(t, s, "conv_trip")["conv_trip"] {
		t.Fatal("conv_trip still kept once noted")
	}
	e.sessions("server", main)
	wantShown(t, e, "noted, no longer listed", []Todo{todo}, todo)
	again := newTodoEnv(t, database)
	fakeBackfill(again.s)
	again.sessions("server", main)
	wantShown(t, again, "after a restart", []Todo{todo}, todo)
	if givenUp(t, database, "conv_trip") || slices.Contains(again.s.spaceBackfillKept(), "conv_trip") {
		t.Fatal("conv_trip given up, or kept again, after a restart")
	}
}

// The regression check of the backfill, a chat on another computer: the Lark agent's chats run on the computer its
// settings name, the Inbox AI twin's on its own, and any start may name one. Such a chat quiet since before the upgrade
// was kept only on the computers the assistant ran on, none of which has its transcript, and a verdict read only the
// assistant's computer's list: it was given up though its computer was on, its to-do hidden from extensions for good,
// and, with no extension at all, the outcome line of a task it opened held and lost at the next restart. It is kept on
// the computer the origins book places it on too now, told by that computer's list while its note cannot be written,
// and given up only once that computer too was on for the whole wait.
func TestSpaceBackfillKeepsAChatOnTheComputerItStartedOn(t *testing.T) {
	database := todoTestDB(t)
	dir := t.TempDir()
	ctx := context.Background()
	main := scopeSession("conv1", "Persona", "")
	main.Assistant = true
	start := func() (*todoEnv, *noteFailingStore, *backfillTimers) {
		f := newFakeHub().withMachine()
		f.setSessions("box", proto.Session{SessionID: "s1", Title: "Fix login", Cwd: "/code/weather/ios"})
		f.setSessions("studio") // on: its chats are quiet
		f.setItems(proto.Item{Kind: proto.KindText, Role: "assistant", Text: outcomeReply})
		f.mu.Lock()
		f.hello.KB = &KBSettings{}
		f.mu.Unlock()
		st := &noteFailingStore{Store: repositorystore.New(database)}
		s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return overrideRepos(st.Store, st) }, Logf: testLogf(t), KB: &knowledge.Options{Dir: dir}}))
		t.Cleanup(s.knowledge.End)
		clock := fakeBackfill(s)
		setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
		e := &todoEnv{t: t, s: s, f: f}
		e.sessions("server", main)
		return e, st, clock
	}
	e, _, _ := start()
	if _, err := kbEng(t, e.s).Apply(kb.KindProject, "Weather App", kb.Update{Dirs: []string{"box:/code/weather"}}); err != nil {
		t.Fatal(err)
	}
	// The Lark agent's chats on studio, quiet since before the manager noted spaces: one's transcript is there, the
	// other's is gone.
	e.s.originSet(ctx, "studio", "conv_far", OriginLarkAgent, "", "")
	e.s.originSet(ctx, "studio", "conv_far_gone", OriginLarkAgent, "", "")
	crash, err := e.s.createTodo(ctx, "Fix the landscape crash", "", "conv_far", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.s.linkTodoAgent(ctx, crash.ID, "box", "s1", "Fix login", "/code/weather/ios", "claude"); err != nil {
		t.Fatal(err)
	}
	prints, err := e.s.createTodo(ctx, "Order the prints", "", "conv_far_gone", "")
	if err != nil {
		t.Fatal(err)
	}
	all := []Todo{crash, prints}
	e.s.knowledge.End()
	e, st, clock := start() // the upgrade's first start
	timers := fakeOutcomeTimers(e.s)
	wantShown(t, e, "never noted", all)
	for _, id := range []string{"conv_far", "conv_far_gone"} {
		if !keptOn(t, e.s, "studio", id) || !keptOn(t, e.s, "server", id) {
			t.Fatalf("%s not kept on the computer it started on and the assistant's", id)
		}
	}
	// The task closes; studio lists its chat as it is kept to while the note cannot be written: told by studio's list,
	// the outcome line held at the close is written.
	e.f.outcome = `{"outcome":"fixed the landscape crash, PR merged"}`
	timeline := func() []string { return kbEng(t, e.s).Store.Log("weather-app", 20) }
	e.s.recordTaskOutcome(todoNow(e.s, crash.ID), time.Now().UTC())
	if log := timeline(); len(log) != 0 {
		t.Fatalf("the timeline while conv_far cannot be told: %q", log)
	}
	far := scopeSession("conv_far", "Prints", "")
	far.Assistant = true
	st.fail.Store(true)
	e.sessions("studio", far)
	waitFor(t, "the note tried", e.s.listedSpacesWritten)
	timers.fire()
	if log := timeline(); len(log) != 1 || !strings.Contains(log[0], "fixed the landscape crash") {
		t.Fatalf("the timeline once studio lists conv_far: %q", log)
	}
	wantShown(t, e, "conv_far listed by studio", all, crash)
	st.fail.Store(false)
	e.sessions("studio", far) // its note written
	waitFor(t, "the note written", e.s.listedSpacesWritten)
	e.sessions("studio") // quiet again
	if keptOn(t, e.s, "studio", "conv_far") {
		t.Fatal("conv_far still kept once noted")
	}
	wantShown(t, e, "conv_far noted", all, crash)
	// conv_far_gone: not given up while studio is off, however long; given up once studio was on for the whole wait.
	e.f.mu.Lock()
	e.f.down = map[string]bool{"studio": true}
	e.f.mu.Unlock()
	for range 10 {
		clock.advance(spaceBackfillWait)
		clock.fire()
	}
	if givenUp(t, database, "conv_far_gone") || keptOn(t, e.s, "studio", "conv_far_gone") {
		t.Fatal("conv_far_gone given up, or still kept, while studio is off")
	}
	e.f.mu.Lock()
	e.f.down = nil
	e.f.mu.Unlock()
	clock.advance(spaceBackfillTick)
	clock.fire()
	if !keptOn(t, e.s, "studio", "conv_far_gone") {
		t.Fatal("conv_far_gone not kept on studio again once it is on")
	}
	clock.advance(spaceBackfillWait)
	clock.fire()
	if !givenUp(t, database, "conv_far_gone") {
		t.Fatal("conv_far_gone not given up once studio was on for the whole wait")
	}
	if givenUp(t, database, "conv_far") {
		t.Fatal("conv_far given up")
	}
	e.s.knowledge.End()
	again, _, _ := start()
	wantShown(t, again, "after a restart", all, crash)
}
func TestProfileKeepsRegisteredSpaceConversations(t *testing.T) {
	database := todoTestDB(t)
	e := newTodoEnv(t, database)
	s, ctx := e.s, t.Context()
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main-space" })
	if err := database.NoteConversationSpaces(ctx, []db.ConversationSpace{
		{MachineID: "server", SessionID: "space-a", Space: SpaceHealth},
		{MachineID: "server", SessionID: "space-b", Space: SpaceHealth},
	}); err != nil {
		t.Fatal(err)
	}
	s.invalidateSpaceCatalog()
	if catalog, err := database.SpaceConversations(ctx); err != nil || len(catalog) != 2 {
		t.Fatalf("space catalog = %+v, %v", catalog, err)
	}
	if refs, ok := s.spaceKeepRefs(ctx); !ok || len(refs) != 2 {
		t.Fatalf("space keep refs = %+v, ok=%v", refs, ok)
	}
	has := func(p *Profile, id string) bool {
		return p != nil && slices.Contains(p.Keep, SessionRef{MachineID: "server", SessionID: id})
	}
	p := s.profile(ctx, []TaskView{}, &TodoReport{})
	if !has(p, "space-a") || !has(p, "space-b") {
		t.Fatalf("registered Space chats missing from keep: %+v", p)
	}
	if _, err := s.setArchived(ctx, "server", "space-b", true, titleByUser); err != nil {
		t.Fatal(err)
	}
	s.invalidateSpaceCatalog()
	if p = s.profile(ctx, []TaskView{}, &TodoReport{}); !has(p, "space-a") || has(p, "space-b") {
		t.Fatalf("archived Space chat kept: %+v", p)
	}
	raw, _ := json.Marshal(deletedConversation{Machine: "server", ID: "space-a", Space: SpaceHealth})
	if err := database.PutConversationDeletion(ctx, "server", "space-a", raw); err != nil {
		t.Fatal(err)
	}
	s.invalidateSpaceCatalog()
	if p = s.profile(ctx, []TaskView{}, &TodoReport{}); has(p, "space-a") {
		t.Fatalf("deleted Space chat kept: %+v", p)
	}
}
func TestNoteSpaceAdoptsKnownHistoryOnce(t *testing.T) {
	database := todoTestDB(t)
	e := newTodoEnv(t, database)
	s := e.s
	ctx := t.Context()
	row := db.ConversationSpace{MachineID: "server", SessionID: "space-adopt", Space: SpaceHealth}
	s.noteConversationSpaces(ctx, []db.ConversationSpace{row}) // no durable generation yet
	if got, err := database.LogicalConversation(ctx, "server", "space-adopt"); err != nil || got != nil {
		t.Fatalf("adopted without a history generation: %+v, %v", got, err)
	}
	if err := database.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "server", SessionID: "space-adopt", History: "generation-adopt", Revision: 7,
		ThroughSeq: 1, Tail: true, Items: []proto.Item{{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "question"}},
	}); err != nil {
		t.Fatal(err)
	}
	// This is the Component.Sync path the production history Sweep calls (not the share-only root historySync wrapper).
	// The sync may probe the node even when the durable page is current; answer with the same generation.
	from, to := 0, 1
	e.f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
		return historyPage{History: "generation-adopt", FromSeq: &from, ToSeq: &to, Items: []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "question"},
		}}, nil
	})
	if err := s.durableHistory().Sync(ctx, database, "server", proto.Session{
		SessionID: "space-adopt", Assistant: true, Status: proto.StatusOffline, Rev: 7,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := database.LogicalConversation(ctx, "server", "space-adopt")
	if err != nil || got == nil || len(got.Segments) != 1 {
		t.Fatalf("adopted at registration: %+v, %v", got, err)
	}
	s.adoptSpaceConversations(ctx, database, []db.ConversationSpace{row})
	got, err = database.LogicalConversation(ctx, "server", "space-adopt")
	if err != nil || got == nil || len(got.Segments) != 1 {
		t.Fatalf("repeat adoption changed the identity: %+v, %v", got, err)
	}
}
func TestRegisteredUnlistedSpaceConversationIsReadableButNotWritable(t *testing.T) {
	database := todoTestDB(t)
	e := newTodoEnv(t, database)
	s, ctx := e.s, t.Context()
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main-space" })
	for _, id := range []string{"space-reader", "space-missing"} {
		s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "server", SessionID: id, Space: SpaceHealth}})
	}
	e.f.setSessions("server", proto.Session{SessionID: "space-reader", Assistant: true, Cwd: identity.HealthDir("/home/owner")})
	if err := database.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "server", SessionID: "space-missing", History: "generation-missing", Revision: 9,
		ThroughSeq: 2, Tail: true, Items: []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "original question"},
			{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "durable answer"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	c, err := s.assistantConversation(ctx, "space-missing")
	if err != nil || !c.LogicalPlaceholder || c.Space != SpaceHealth {
		t.Fatalf("lookup fallback = %+v, %v", c, err)
	}
	read, err := s.toolConversationRead(ctx, "space-reader", json.RawMessage(`{"id":"space-missing","turns":10}`))
	if err != nil || !strings.Contains(read, "durable answer") {
		t.Fatalf("read = %q, %v", read, err)
	}
	list, err := s.toolConversationsList(ctx, "space-reader", json.RawMessage(`{"include_archived":true}`))
	if err != nil || !strings.Contains(list, "space-missing") {
		t.Fatalf("list = %q, %v", list, err)
	}
	_, err = s.toolConversationSend(ctx, "space-reader", json.RawMessage(`{"id":"space-missing","text":"do not send"}`))
	want := i18n.T(i18n.From(ctx), "assistant-conversation_segments.unlisted")
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("send error = %v, want the explicit unlisted reason", err)
	}
}
