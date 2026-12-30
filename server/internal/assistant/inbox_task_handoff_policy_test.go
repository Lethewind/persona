//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestInboxTaskOwnerBotHandoffPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, source, kind string
		want               bool
	}{
		{"owner request", "larkcli", "bot_handoff", false},
		{"ordinary human chat", "larkcli", KindDM, true},
		{"legacy human chat", "larkcli", KindBot, true},
		{"another connector's kind", "example", "bot_handoff", true},
		{"another connector's copy of a Lark chat", "example", KindBot, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := &record.InboxItem{Source: tc.source, Kind: tc.kind, SourceTrusted: boolPtr(tc.source == "larkcli"), Connector: taskNotification("ou_example")}
			if got := it.TaskLinkEligible(); got != tc.want {
				t.Fatalf("eligibility = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestInboxTaskOwnerBotHandoffSkipsBothRouters(t *testing.T) {
	h, todo, it := taskRecheckHub(t)
	const pr = "https://github.com/example/project/pull/123"
	h.Service.todos.mu.Lock()
	h.Service.todos.todos[todo.ID].PRURL = pr
	h.Service.todos.mu.Unlock()
	it.Source, it.Kind, it.Connector, it.SourceTrusted = "larkcli", "bot_handoff", taskNotification("ou_example"), boolPtr(true)
	it.Context = pr
	model, calls := captureModel(t, `{"task_id":"`+todo.ID+`","evidence":"`+todo.Title+`"}`)
	h.in.setModel(model)

	h.Service.linkInboxTaskURLs(context.Background())
	if it.Agent.TodoID != "" {
		t.Fatalf("the URL router linked an owner request to %q", it.Agent.TodoID)
	}
	if h.Service.linkTask(context.Background(), it, []prompts.InboxTask{{ID: todo.ID, Title: todo.Title}}) ||
		it.Agent.TodoID != "" || len(calls()) != 0 {
		t.Fatalf("the owner request was judged or linked: %+v, calls=%d", it.Agent, len(calls()))
	}
	out, code, err := h.Service.recheckInboxTask(context.Background(), it.ID)
	if err != nil || code != http.StatusOK || out.Status != "excluded" || out.Method != "policy" || len(calls()) != 0 {
		t.Fatalf("recheck: %d %+v %v; calls=%d", code, out, err, len(calls()))
	}
}

func TestInboxTaskOwnerBotHandoffClearsStoredLinkOnly(t *testing.T) {
	h, todo, it := taskRecheckHub(t)
	it.Source, it.Kind, it.Connector, it.SourceTrusted = "larkcli", "bot_handoff", taskNotification("ou_example"), boolPtr(true)
	it.Agent.TodoID = todo.ID
	it.Handoffs = []InboxHandoff{{MachineID: "box", SessionID: "main", At: time.Now().UTC()}}
	before := *it.Agent
	handoffs := string(rawJSON(it.Handoffs))
	chain := string(rawJSON(it.Chain))
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = false })
	model, calls := captureModel(t, `{"task_id":"`+todo.ID+`","evidence":"`+todo.Title+`"}`)
	h.in.setModel(model)

	code, out := inboxCall(t, h.routes(), "POST", "/api/v1/inbox/"+it.ID+"/task-link/recheck", "")
	before.TodoID = ""
	if code != http.StatusOK || out["status"] != "cleared" || out["method"] != "policy" ||
		string(rawJSON(before)) != string(rawJSON(it.Agent)) {
		t.Fatalf("correction: %d %+v; agent %+v", code, out, it.Agent)
	}
	if !it.Open() || it.Handling.State != record.HandlingDone || it.Suggestion.Version != 3 ||
		string(rawJSON(it.Handoffs)) != handoffs || string(rawJSON(it.Chain)) != chain ||
		len(calls()) != 0 || len(h.f.notices()) != 0 {
		t.Fatal("link correction changed handling or the handoff, called the model, or sent a message")
	}
	h.Service.linkInboxTaskURLs(context.Background())
	_, read := inboxCall(t, h.routes(), "GET", "/api/v1/inbox/"+it.ID, "")
	if a, ok := read["agent"].(map[string]any); !ok || a["todo_id"] != nil {
		t.Fatalf("the cleared association reappeared: %+v", read)
	}
	if got := todoNow(h.Service, todo.ID); got.DoneAt != nil {
		t.Fatal("link correction closed the task")
	}
}

func TestInboxTaskOwnerBotHandoffStaleLinkDoesNotSignal(t *testing.T) {
	s, f := newQuietService(t)
	turnInboxSignalsOn(t, s)
	todo := supervisedTodo(t, s, "Restore the terminal entry")
	it := linkedItem(s, "larkcli:owner-request", todo.ID, "message", "Check account limits", 1)
	it.Source, it.Kind, it.Connector, it.SourceTrusted = "larkcli", "bot_handoff", taskNotification("ou_example"), boolPtr(true)

	s.superviseInbox(context.Background(), s.inbox.inboxRefs([]*record.InboxItem{it}), inboxRefMap(map[*record.InboxItem]bool{it: true}, &s.inbox))
	if signal, ok := pendingInbox(s, todo.ID); ok {
		t.Fatalf("the owner's request raised a third-party task signal: %+v", signal)
	}
	if count, last := it.Agent.Signaled(); count != 0 || last != "" || len(f.notices()) != 0 {
		t.Fatal("the owner request was counted or announced as task activity")
	}
}

func TestInboxTaskOwnerBotHandoffDoesNotFollowContinuation(t *testing.T) {
	s, _ := continuesService(t)
	previous := supervisedTodo(t, s, "Old work")
	next := supervisedTodo(t, s, "Continuing work")
	closeTodo(t, s, previous.ID)
	continuesTask(t, s, next.ID, previous.ID)
	it := heldItem(s, previous.ID)
	s.inbox.Hold()
	it.Source, it.Kind, it.Connector, it.SourceTrusted = "larkcli", "bot_handoff", taskNotification("ou_example"), boolPtr(true)
	s.inbox.Release()

	s.superviseInbox(context.Background(), s.inbox.inboxRefs([]*record.InboxItem{it}), nil)
	if got := linkOf(s, it); got != previous.ID {
		t.Fatalf("an excluded owner request followed the task to %q", got)
	}
	if signal, ok := pendingInbox(s, next.ID); ok {
		t.Fatalf("the continuing task received an owner request: %+v", signal)
	}
}
