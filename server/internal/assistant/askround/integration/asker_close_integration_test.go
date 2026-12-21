package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
)

// The asking conversation's side of #18759, end to end through the exported Service API: an expired ask_user becomes a
// question to-do; the conversation that asked closes it itself when the user answered in the chat or later work
// overtook it, and is not told the question was dropped; one asked as irreversible takes the owner's confirmation; the
// snapshot marks the question as the asker's own to judge. The record-level coordination's units are in askround.

const askTodoArgs = `{"why_owner":"priority","prior_decision":"none","new_context":"the release PR is ready","questions":[{"question":"Merge the release PR now?","header":"Merge","recommend":"Merge (Recommended)","options":[` +
	`{"label":"Merge (Recommended)","description":"CI is green"},{"label":"Wait","description":"until the review is in"}]}]}`

const askDeadlineArgs = `{"why_owner":"priority","prior_decision":"none","new_context":"the release PR is ready","deadline":"6h","reversible":false,"questions":[{"question":"Merge the release PR now?","header":"Merge",` +
	`"recommend":"Merge","options":[{"label":"Merge","description":"CI is green"},{"label":"Wait"}]}]}`

// askTodoOf expires a question asked with args and returns the to-do id it became.
func (e *askerEnv) askTodoOf(args string) string {
	e.t.Helper()
	ix, _ := e.expire(args)
	return askTodoID(ix)
}

// app calls an app route as the apps do.
func (e *askerEnv) app(method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set(feedwindow.Header, feedwindow.Feature)
	w := httptest.NewRecorder()
	e.s.ServeHTTP(w, r)
	return w
}

func (e *askerEnv) mustApp(method, path, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	w := e.app(method, path, body)
	if w.Code != http.StatusOK {
		e.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	return w
}

// todoOpen says whether the to-do is still open, read through its app route.
func (e *askerEnv) todoOpen(id string) bool {
	e.t.Helper()
	w := e.mustApp(http.MethodGet, "/api/v1/todos/"+id, "")
	var body struct {
		Todo struct {
			DoneAt *time.Time `json:"done_at"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		e.t.Fatalf("decode todo: %v (%s)", err, w.Body)
	}
	return body.Todo.DoneAt == nil
}

// Closed by its asker, the question tells nobody it was dropped: the tool says so, the to-do closes, and a later close
// or deletion from anywhere still tells nothing.
func TestAskTodoClosedByItsAskerTellsNothing(t *testing.T) {
	e := newAskerEnv(t)
	id := e.askTodoOf(askTodoArgs)
	res := e.closeTodo("c1x1x1", id)
	if !strings.HasPrefix(res, "Completed: ") || !strings.Contains(res, `no "dropped" message follows`) {
		t.Fatalf("todo_complete: %q", res)
	}
	if e.todoOpen(id) {
		t.Fatal("the to-do is still open")
	}
	time.Sleep(100 * time.Millisecond) // sleep-ok: a dropped notice dispatched in the background would have gone by now
	if got := e.hub.told("c1x1x1"); len(got) != 0 {
		t.Fatalf("the asker was told %q", got)
	}
	// Closed again through the app afterwards (a delete or close from anywhere), the asker is still told nothing.
	e.mustApp(http.MethodDelete, "/api/v1/todos/"+id, "")
	time.Sleep(100 * time.Millisecond) // sleep-ok: a dropped notice dispatched in the background would have gone by now
	if got := e.hub.told("c1x1x1"); len(got) != 0 {
		t.Fatalf("a later close told the asker %q", got)
	}
}

// Closed by another conversation (or by hand), the asker is still told once that the question was dropped.
func TestAskTodoClosedByAnotherConversationTellsTheAsker(t *testing.T) {
	e := newAskerEnv(t)
	id := e.askTodoOf(askTodoArgs)
	if res := e.closeTodo("m1", id); strings.Contains(res, `no "dropped" message follows`) {
		t.Fatalf("another conversation's close was taken as the asker's: %q", res)
	}
	waitFor(t, "the dropped notice", func() bool { return len(e.hub.told("c1x1x1")) > 0 })
	if got := e.hub.told("c1x1x1"); len(got) != 1 || !strings.Contains(got[0], "没有在待办里给答案") {
		t.Fatalf("told %q, want one dropped notice", got)
	}
}

// A question asked as irreversible is never closed on the asking conversation's own judgment: the owner confirms on
// the phone. Declined, nothing changes; allowed, it closes and tells nothing.
func TestIrreversibleAskTodoClosedByItsAskerTakesConfirmation(t *testing.T) {
	e := newAskerEnv(t)
	id := e.askTodoOf(askDeadlineArgs)
	declined := false
	testkit.Go(t, func() {
		card := e.hub.nextCard(t)
		if card.ToolName != "todo_complete" || card.SessionID != "c1x1x1" {
			t.Errorf("card %+v", card)
		}
		raw, _ := json.Marshal(proto.Resolution{Allow: &declined})
		if _, err := e.s.Action(context.Background(), assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
			t.Errorf("answer card: %v", err)
		}
	})
	if res := e.closeTodo("c1x1x1", id); !strings.Contains(res, "declined") {
		t.Fatalf("declined close: %q", res)
	}
	if !e.todoOpen(id) {
		t.Fatal("closed though declined")
	}

	allowed := true
	testkit.Go(t, func() {
		card := e.hub.nextCard(t)
		raw, _ := json.Marshal(proto.Resolution{Allow: &allowed})
		if _, err := e.s.Action(context.Background(), assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
			t.Errorf("answer card: %v", err)
		}
	})
	if res := e.closeTodo("c1x1x1", id); !strings.HasPrefix(res, "Completed: ") {
		t.Fatalf("allowed close: %q", res)
	}
	if e.todoOpen(id) {
		t.Fatal("still open though allowed")
	}
	time.Sleep(100 * time.Millisecond) // sleep-ok: a dropped notice dispatched in the background would have gone by now
	if got := e.hub.told("c1x1x1"); len(got) != 0 {
		t.Fatalf("the asker was told %q", got)
	}
}

// Closed by another conversation, an irreversible question still takes the owner's confirmation: only the asker is
// spared the "dropped" notice, nobody is spared the confirmation.
func TestIrreversibleAskTodoClosedByAnotherConversationTakesConfirmation(t *testing.T) {
	e := newAskerEnv(t)
	id := e.askTodoOf(askDeadlineArgs)
	declined := false
	testkit.Go(t, func() {
		card := e.hub.nextCard(t)
		if card.ToolName != "todo_complete" || card.SessionID != "m1" {
			t.Errorf("card %+v", card)
		}
		raw, _ := json.Marshal(proto.Resolution{Allow: &declined})
		if _, err := e.s.Action(context.Background(), assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
			t.Errorf("answer card: %v", err)
		}
	})
	if res := e.closeTodo("m1", id); !strings.Contains(res, "declined") {
		t.Fatalf("declined close: %q", res)
	}
	if !e.todoOpen(id) {
		t.Fatal("closed though declined")
	}
}

// The snapshot line says when the owner wrote in the asking conversation after the question was asked (only there),
// and only the asking conversation's own snapshot marks its question as its own to judge.
func TestAskTodoSnapshotMarksTheUserWritingSince(t *testing.T) {
	e := newAskerEnv(t)
	id := e.askTodoOf(askTodoArgs)
	if snap := e.snapshot("c1x1x1"); !strings.Contains(snap, id) || strings.Contains(snap, "本对话问的，之后用户在本对话里说过话") {
		t.Fatalf("fresh question's snapshot:\n%s", snap)
	}
	e.s.UserSpoke(context.Background(), assistant.SessionRef{MachineID: "server", SessionID: "m1"}) // another conversation
	if snap := e.snapshot("c1x1x1"); strings.Contains(snap, "之后用户在本对话里说过话") {
		t.Fatalf("marked by a message in another conversation:\n%s", snap)
	}
	e.s.UserSpoke(context.Background(), assistant.SessionRef{MachineID: "server", SessionID: "c1x1x1"})
	if snap := e.snapshot("c1x1x1"); !strings.Contains(snap, id) || !strings.Contains(snap, "本对话问的，之后用户在本对话里说过话") {
		t.Fatalf("the asker's snapshot after the user wrote:\n%s", snap)
	}
	// Another conversation reads the question without the mark, so it is not told to judge and close it.
	if snap := e.snapshot("m1"); !strings.Contains(snap, id) || strings.Contains(snap, "本对话问的，") || strings.Contains(snap, "之后用户在本对话里说过话") {
		t.Fatalf("another conversation's snapshot:\n%s", snap)
	}
}

// The mark comes from the persisted engagement record: a new assistant on the same database still sees that the owner
// wrote in the asking conversation after the question.
func TestAskTodoSnapshotMarkSurvivesARestart(t *testing.T) {
	e := newAskerDBEnv(t)
	id := e.askTodoOf(askTodoArgs)
	e.s.UserSpoke(context.Background(), assistant.SessionRef{MachineID: "server", SessionID: "c1x1x1"})
	again := e.again()
	if snap := again.snapshot("c1x1x1"); !strings.Contains(snap, id) || !strings.Contains(snap, "之后用户在本对话里说过话") {
		t.Fatalf("after a restart:\n%s", snap)
	}
}

// After the asker closed its question, no deadline default goes: the default could contradict the answer the user gave
// in the chat (the deadline rule itself is askround's, pinned there).
func TestAskTodoAskerClosedQuestionStaysClosed(t *testing.T) {
	e := newAskerEnv(t)
	id := e.askTodoOf(askTodoArgs)
	if res := e.closeTodo("c1x1x1", id); !strings.Contains(res, `no "dropped" message follows`) {
		t.Fatalf("asker close: %q", res)
	}
	// The owner reopens it: the asker's close keeps no deadline default from following even then.
	e.mustApp(http.MethodPatch, "/api/v1/todos/"+id, `{"done":false}`)
	if !e.todoOpen(id) {
		t.Fatal("the reopened to-do is not open")
	}
}

// A question the owner answered is an ordinary to-do to close: the decision goes to the asking conversation once, and
// after a reopen the asker's close is ordinary too (nothing to claim or tell).
func TestAskTodoAnsweredAndReopenedClosesAsAnyOther(t *testing.T) {
	e := newAskerDBEnv(t)
	id := e.askTodoOf(askTodoArgs)
	e.mustApp(http.MethodPost, "/api/v1/todos/"+id+"/decisions", `{"question":"Merge the release PR now?","choice":"Wait"}`)
	waitFor(t, "the owner's answer", func() bool { return len(e.hub.told("c1x1x1")) > 0 })
	e.mustApp(http.MethodPatch, "/api/v1/todos/"+id, `{"done":false}`)
	if res := e.closeTodo("c1x1x1", id); !strings.HasPrefix(res, "Completed: ") || strings.Contains(res, "dropped") {
		t.Fatalf("close after the answer: %q", res)
	}
}

// Closed by its asker and reopened by the owner, the question is the owner's again: no snapshot marks it the asker's to
// judge, and the asker's next todo_complete is an ordinary close.
func TestAskTodoReopenedAfterTheAskersCloseIsTheOwnersAgain(t *testing.T) {
	e := newAskerEnv(t)
	id := e.askTodoOf(askTodoArgs)
	if res := e.closeTodo("c1x1x1", id); !strings.Contains(res, `no "dropped" message follows`) {
		t.Fatalf("first close: %q", res)
	}
	e.mustApp(http.MethodPatch, "/api/v1/todos/"+id, `{"done":false}`)
	if snap := e.snapshot("c1x1x1"); !strings.Contains(snap, id) || strings.Contains(snap, "本对话问的，") {
		t.Fatalf("the reopened question is marked the asker's again:\n%s", snap)
	}
	if res := e.closeTodo("c1x1x1", id); !strings.HasPrefix(res, "Completed: ") || strings.Contains(res, "dropped") {
		t.Fatalf("second close: %q", res)
	}
}

// A decision the owner recorded but that never went (its relay failed because the asking conversation could not be
// reached) is relayed instead of the asker's close, not lost: the close claims, closes the to-do, and the owner's
// answer arrives in the conversation with the result saying so. Without the fix the to-do closed as dropped and the
// decision stayed in the ledger forever (askTodoDecided stops at a done to-do).
func TestAskTodoWaitingDecisionGoesInsteadOfTheAskerClose(t *testing.T) {
	e := newAskerDBEnv(t)
	id := e.askTodoOf(askTodoArgs)
	// The asking conversation is gone and there is no main conversation: the recorded decision cannot be relayed and
	// waits in the ledger.
	e.hub.dropSession("c1x1x1")
	relayAttempts := e.hub.sessionGets("c1x1x1")
	e.mustApp(http.MethodPost, "/api/v1/todos/"+id+"/decisions", `{"question":"Merge the release PR now?","choice":"Wait"}`)
	waitFor(t, "the decision's relay attempted", func() bool { return e.hub.sessionGets("c1x1x1") > relayAttempts })
	// The conversation is back; the close must relay the decision it finds waiting (retrying while a claim the failed
	// relay left settles).
	e.hub.restoreSession(proto.Session{SessionID: "c1x1x1", MachineID: "server", Title: "Release chat", Assistant: true, Status: proto.StatusIdle})
	var res string
	waitFor(t, "the close takes the question", func() bool {
		res = e.closeTodo("c1x1x1", id)
		return !strings.Contains(res, "Nothing changed")
	})
	if !strings.Contains(res, "the owner decided meanwhile") {
		t.Fatalf("the waiting decision did not go instead of the close: %q", res)
	}
	waitFor(t, "the owner's answer in the conversation", func() bool { return strings.Contains(strings.Join(e.hub.told("c1x1x1"), "\n"), "Wait") })
	if got := strings.Join(e.hub.told("c1x1x1"), "\n"); strings.Contains(got, "没有在待办里给答案") {
		t.Fatalf("the asker was told its question was dropped: %q", got)
	}
	if e.todoOpen(id) {
		t.Fatal("the to-do is still open")
	}
}

// A decision recorded AFTER the asking conversation closed its question still reaches it: the close keeps the ledger
// read by the decision loop from being stranded on a done to-do (#18759's reconciliation).
func TestAskTodoDecisionAfterTheAskerCloseStillGoes(t *testing.T) {
	e := newAskerDBEnv(t)
	id := e.askTodoOf(askTodoArgs)
	if res := e.closeTodo("c1x1x1", id); !strings.Contains(res, `no "dropped" message follows`) {
		t.Fatalf("asker close: %q", res)
	}
	e.mustApp(http.MethodPost, "/api/v1/todos/"+id+"/decisions", `{"question":"Merge the release PR now?","choice":"Merge"}`)
	waitFor(t, "the owner's late answer in the conversation", func() bool {
		return strings.Contains(strings.Join(e.hub.told("c1x1x1"), "\n"), "Merge")
	})
}
