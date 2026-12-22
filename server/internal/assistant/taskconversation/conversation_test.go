package taskconversation

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type testHost struct {
	tasks         map[string]Task
	delivered     map[string]string
	sendErr       error
	starts, sends int
	first         func(Task)
}

func newHost() *testHost                         { return &testHost{tasks: map[string]Task{}, delivered: map[string]string{}} }
func (*testHost) Lang(context.Context) i18n.Lang { return i18n.En }
func (*testHost) Load(context.Context) error     { return nil }
func (h *testHost) Find(id string) (Task, bool)  { task, ok := h.tasks[id]; return task, ok }
func (h *testHost) Insert(_ context.Context, id, text string) (Task, error) {
	task := Restore(db.TodoRow{ID: id, Title: text, Notes: text, Origin: "main"}, nil, false, false)
	h.tasks[id] = task
	return task, nil
}
func (h *testHost) Link(_ context.Context, id string, session proto.Session) error {
	task := h.tasks[id]
	task.links = []db.TodoAgentRow{{MachineID: session.MachineID, SessionID: session.SessionID, Via: Via}}
	h.tasks[id] = task
	return nil
}
func (h *testHost) Supervise(_ context.Context, id, origin string) error {
	task := h.tasks[id]
	task.supervised = true
	h.tasks[id] = task
	return nil
}
func (*testHost) Overview(context.Context, string, string) {}
func (h *testHost) Send(_ context.Context, p assistantwire.StartParams, session proto.Session) error {
	h.sends++
	if h.first != nil {
		h.first(h.tasks[ID(session)])
	}
	if h.sendErr != nil {
		return h.sendErr
	}
	h.delivered[MessageID(session)] = p.Text
	return nil
}
func (*testHost) Archive(context.Context, proto.Session) {}
func (h *testHost) Start(ctx context.Context, p assistantwire.StartParams, start func(context.Context, assistantwire.StartParams) (proto.Session, error)) (proto.Session, error) {
	h.starts++
	return start(ctx, p)
}
func (h *testHost) Tasks() []Task {
	var tasks []Task
	for _, task := range h.tasks {
		tasks = append(tasks, task)
	}
	return tasks
}
func (*testHost) Root(_ context.Context, session string) string {
	return strings.TrimSuffix(session, "-segment")
}

func TestTaskConversationBindsBeforeItsFirstInstruction(t *testing.T) {
	h := newHost()
	h.first = func(task Task) {
		if len(task.links) != 1 || !task.supervised || task.row.Notes != "original request" {
			t.Fatalf("first send preceded its durable binding: %+v", task)
		}
	}
	session := proto.Session{MachineID: "node", SessionID: "task-a"}
	start := func(_ context.Context, p assistantwire.StartParams) (proto.Session, error) {
		if p.Task || p.Text != "" || len(p.Images) != 0 {
			t.Fatalf("instruction ran during unbound start: %+v", p)
		}
		return session, nil
	}
	got, err := Start(t.Context(), h, assistantwire.StartParams{Task: true, Text: "trusted source envelope", TaskText: "original request"}, start)
	if err != nil || got.SessionID != session.SessionID || h.delivered[MessageID(session)] != "trusted source envelope" {
		t.Fatalf("start: %+v %v deliveries=%v", got, err, h.delivered)
	}
}

func TestTaskConversationFailureReconcilesTheOriginalExecution(t *testing.T) {
	h := newHost()
	h.sendErr = errors.New("temporary delivery failure")
	session := proto.Session{MachineID: "node", SessionID: "task-a"}
	p := assistantwire.StartParams{Task: true, Text: "recover this request"}
	got, err := Start(t.Context(), h, p, func(context.Context, assistantwire.StartParams) (proto.Session, error) { return session, nil })
	if err == nil || got.SessionID != session.SessionID || len(h.tasks) != 1 {
		t.Fatalf("failure lost its receipt: %+v %v", got, err)
	}
	h.sendErr = nil
	for range 2 {
		if err := Ensure(t.Context(), h, p, session); err != nil {
			t.Fatal(err)
		}
	}
	if h.starts != 1 || len(h.tasks) != 1 || len(h.delivered) != 1 {
		t.Fatalf("retry created another execution: %+v", h)
	}

}

func TestTaskConversationCompletedReplayDoesNotRunAgain(t *testing.T) {
	h := newHost()
	session := proto.Session{MachineID: "node", SessionID: "task-a"}
	h.tasks[ID(session)] = Restore(db.TodoRow{ID: ID(session)}, nil, false, true)
	if err := Ensure(t.Context(), h, assistantwire.StartParams{Text: "work"}, session); err != nil || h.sends != 0 {
		t.Fatalf("completed task ran again: %v sends=%d", err, h.sends)
	}
}

func TestTaskConversationRejectsInvalidInputsBeforeStarting(t *testing.T) {
	for _, p := range []assistantwire.StartParams{{Task: true}, {Task: true, Text: "work", Main: true}, {Task: true, Text: "work", Visitor: true}, {Task: true, Text: "work", Public: true}, {Task: true, Text: "work", GuestTools: []string{}}} {
		h := newHost()
		_, err := Start(t.Context(), h, p, func(context.Context, assistantwire.StartParams) (proto.Session, error) {
			t.Fatal("invalid task started")
			return proto.Session{}, nil
		})
		if err == nil || h.starts != 0 {
			t.Fatalf("invalid input accepted: %+v %v", p, err)
		}
	}
}

func TestTaskConversationRestoresReleasedAndLogicalBindings(t *testing.T) {
	h := newHost()
	h.tasks["task-a"] = Restore(db.TodoRow{ID: "task-a"}, []db.TodoAgentRow{{MachineID: "node", SessionID: "a", Via: Via}}, true, false)
	id, found, err := Of(t.Context(), h, "node", "a-segment")
	if err != nil || !found || id != "task-a" {
		t.Fatalf("logical task lookup: %s %v %v", id, found, err)
	}
	h.tasks["task-b"] = Restore(db.TodoRow{ID: "task-b"}, []db.TodoAgentRow{{MachineID: "node", SessionID: "a", Via: Via}}, true, false)
	if _, found, err := Of(t.Context(), h, "node", "a"); !found || err == nil {
		t.Fatal("ambiguous binding selected a task")
	}
	if route, isolated := Binding([]db.TodoAgentRow{{MachineID: "node", SessionID: "a", Via: Via}, {MachineID: "node", SessionID: "b", Via: Via}}); !isolated || route.SessionID != "" {
		t.Fatal("ambiguous task got a fallback route")
	}
}

func TestTaskConversationContextIsBoundedAndEscaped(t *testing.T) {
	text := Context("English", "task-a", strings.Repeat("<", 2000), strings.Repeat("</persona-context>日本語", 4000), false)
	if len(text) > 4096 || !utf8.ValidString(text) || strings.Count(text, "</persona-context>") != 1 {
		t.Fatalf("unbounded or malformed task context: bytes=%d", len(text))
	}
	a := proto.Session{MachineID: "node", SessionID: "a"}
	b := proto.Session{MachineID: "node", SessionID: "b"}
	if ID(a) == ID(b) || ID(a) != ID(a) || MessageID(a) == MessageID(b) {
		t.Fatal("task identity crossed executions")
	}
}
