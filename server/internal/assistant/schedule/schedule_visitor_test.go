package schedule

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
)

// A conversation that is not the owner's and changes a task of the owner's takes it over: the task is noted not the
// owner's and lets go of the owner's conversations its runs went on in (the one that scheduled it, its own), so no
// later run goes on in them, not after an edit that reads the latest runtime state, nor after a run that started
// before the change adopts its conversation. The owner's changes, and a noted task's own, keep them.
func TestTaskTakenOverLetsGoOfTheOwnersConversations(t *testing.T) {
	notOwner := requestrole.WithNotOwner(context.Background(), true)
	at := time.Now().UTC().Add(time.Hour)
	owners := Task{ID: "fu_owner", Title: "Check the build", Prompt: "Check the build.", Repeat: RepeatOnce, At: at, Enabled: true,
		MachineID: "server", SessionID: "owner-chat", RunMachineID: "server", RunSessionID: "owner-run", RunLauncher: "claude",
		RunExecution: &TaskExecution{MachineID: "server", Launcher: "claude"}}

	kept := owners
	kept.markNotOwner(context.Background())
	if kept.Visitor || kept.SessionID != "owner-chat" || kept.RunSessionID != "owner-run" || kept.RunExecution == nil {
		t.Fatalf("the owner's change let go of its conversations: %+v", kept)
	}
	taken := owners
	taken.markNotOwner(notOwner)
	if !taken.Visitor || taken.SessionID != "" || taken.RunMachineID != "" || taken.RunSessionID != "" || taken.RunLauncher != "" ||
		taken.RunExecution != nil || taken.MachineID != "server" {
		t.Fatalf("a task taken over keeps the owner's conversations: %+v", taken)
	}
	if sameTaskDefinition(owners, taken) {
		t.Fatal("a task taken over reads as unchanged")
	}
	visitors := owners
	visitors.Visitor = true
	again := visitors
	again.markNotOwner(notOwner)
	if again.SessionID != "owner-chat" || again.RunSessionID != "owner-run" {
		t.Fatalf("a noted task's own change let go of its conversations: %+v", again)
	}

	// A private-DM visitor's change notes the task theirs too, even one another conversation not the owner's took over
	// before; the visitor's own later change keeps its conversations.
	dm := requestrole.WithVisitor(notOwner, "full")
	theirs := visitors
	if theirs.markNotOwner(dm); !theirs.Visitor || theirs.DMVisitor != "full" || theirs.SessionID != "" {
		t.Fatalf("a visitor's change of a task did not note it theirs: %+v", theirs)
	}
	theirs.SessionID = "visitor-chat"
	if theirs.markNotOwner(requestrole.WithVisitor(notOwner, "other")); theirs.SessionID != "visitor-chat" || theirs.DMVisitor != "full" || again.DMVisitor != "" {
		t.Fatalf("a visitor's task let go of its conversation, or another's was noted a visitor's: %+v", theirs)
	}

	// A run recorded while the edit was checked: the owner's edit takes its conversation, the take-over does not.
	current := owners
	current.RunSessionID, current.LastRun = "owner-run-2", time.Now().UTC()
	edited := owners
	edited.Title = "Check the build again"
	if err := MergeTaskEditRuntime(&edited, owners, current); err != nil || edited.RunSessionID != "owner-run-2" {
		t.Fatalf("the owner's edit lost the latest conversation: %+v %v", edited, err)
	}
	edited = taken
	if err := MergeTaskEditRuntime(&edited, owners, current); err != nil || edited.RunSessionID != "" || edited.RunExecution != nil ||
		!edited.LastRun.Equal(current.LastRun) {
		t.Fatalf("an edit taking the task over took back the owner's conversation: %+v %v", edited, err)
	}

	// A run of the owner's task that started before the take-over adopts no conversation into it; a run of the noted
	// task does.
	s, _, _ := skipFixture(t, taken)
	s.AdoptConversation(taken.ID, false, "server", "owner-new", "claude")
	if got, _ := taskByID(s, taken.ID); got.RunSessionID != "" {
		t.Fatalf("a run started for the owner was adopted into a task taken over: %+v", got)
	}
	s.AdoptConversation(taken.ID, true, "server", "visitor-new", "claude")
	if got, _ := taskByID(s, taken.ID); got.RunSessionID != "visitor-new" {
		t.Fatalf("a noted task's run was not adopted: %+v", got)
	}
}

// A private-DM visitor's follow-up never wakes on, fills or posts to the owner's chats or Inbox, however its arguments
// are written (json reads their names whatever their case): the tool refuses what it read, and schedules nothing.
func TestVisitorFollowUpReachesNothingOfTheOwners(t *testing.T) {
	f := newFakeHubST()
	f.settings = &settingsL4{Timezone: "Asia/Shanghai"}
	h := newStorelessSK(t, f)
	visitor := requestrole.WithVisitor(requestrole.WithNotOwner(context.Background(), true), "full")
	for _, extra := range []string{`"wake_on":{"source":"lark","chat":"oc_ceo"}`, `"Wake_On":{"source":"lark","chat":"oc_ceo"}`,
		`"INBOX":"every"`, `"Inbox_Source":"ceo"`, `"inbox_FOLDER":"work"`, `"Delivery":{"channel":"feishu","chat_id":"oc_ceo","thread_id":"omt_1"}`} {
		args := json.RawMessage(`{"at":"1h","prompt":"watch","title":"watch",` + extra + `}`)
		refusal := func() (err error) {
			defer func() { _ = recover() }() // gone on to schedule it, where this test's host has no answer: not refused
			_, err = h.ToolScheduleFollowup(visitor, "server", "visitor-chat", args)
			return err
		}()
		if refusal == nil || !strings.Contains(refusal.Error(), "visitor") {
			t.Errorf("a visitor's follow-up with %s was not refused: %v", extra, refusal)
		}
	}
	if tasks := h.TasksView(context.Background(), func(t Task) bool { return t.Title == "watch" }); len(tasks) != 0 {
		t.Fatalf("a visitor's refused follow-up was scheduled: %+v", tasks)
	}
}
