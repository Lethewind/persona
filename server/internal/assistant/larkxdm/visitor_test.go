package larkxdm

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/proto"
)

// A visitor's conversation and Agent keep what they work with the owner's projects through, and nothing else: the
// owner's own surfaces, a connector's or an extension's tool and a tool nobody listed are all off the allow-list.
func TestVisitorKeepsOnlyItsOwnTools(t *testing.T) {
	closed := []string{"mail_list", "mail_save_attachment", "lark_chats", "larkcli_messages", "lark_agent_reply", "imessage_chats",
		"imessage_send", "message_send", "phone_contacts_search", "iphone_look", "iphone_do", "computer_state", "computer_run",
		"browser_look", "browser_run", "persona_settings", "list_places", "save_place", "inbox_folders", "inbox_replay",
		"inbox_reconcile", "file_transfer", "a2a_sessions", "a2a_send", "kb_folder_read", "kb_agent_search", "kb_agent_read",
		"subscription_list", "meeting_start", "cloud_host_action", "orca_status", "calendar_events", "extx_notes",
		"owner_messages", "decisions_query", "rulebook_read", "task_links", "kb_update", "personal_todo_list", "secret_run", "a_new_tool"}
	for _, name := range closed {
		if VisitorAllows(name, true) || VisitorAllows(name, false) {
			t.Errorf("%s is open to a visitor", name)
		}
	}
	for _, name := range []string{ReplyTool, "kb_get", "kb_search", "kb_list", "conversations_list", "conversation_read",
		"conversation_send", "conversation_new", "agents_list", "agent_read", "agent_start", "task_plan", "task_get", "todo_list",
		"schedule_followup", "workspace_code_read"} {
		if !VisitorAllows(name, true) {
			t.Errorf("%s is closed to a visitor's conversation", name)
		}
	}
	for _, name := range []string{"report_to_supervisor", "todo_decisions", "wait_until", "resource_acquire", "task_spawn", "dispatch_start"} {
		if !VisitorAllows(name, false) || name != "task_spawn" && name != "dispatch_start" && VisitorAllows(name, true) {
			t.Errorf("%s is not an Agent's alone", name)
		}
	}
	tools := []proto.Tool{{Name: "kb_get"}, {Name: "mail_search"}, {Name: ReplyTool}, {Name: "extx_notes"}}
	if got := VisitorTools(tools, true, false); len(got) != len(tools) {
		t.Fatalf("VisitorTools changed another's tools: %v", got)
	}
	kept := VisitorTools(tools, true, true)
	if len(kept) != 2 || !slices.Equal([]string{kept[0].Name, kept[1].Name}, []string{"kb_get", ReplyTool}) || tools[1].Name != "mail_search" {
		t.Fatalf("VisitorTools = %v (input now %v)", kept, tools)
	}
	if res := VisitorRefusal("mail_search"); !res.IsError || res.Content[0].Text == "" {
		t.Fatalf("VisitorRefusal = %+v", res)
	}
}

// VisitorOf walks back to the root a session's own record, or one it came from, names; larkx's books name one too. A
// session nothing tells the origin of is the owner's; what cannot be read, or a chain too long to walk, fails closed.
func TestVisitorOfWalksBack(t *testing.T) {
	from := map[string][]string{"agent": {"child"}, "child": {"full"}, "loop": {"loop2"}, "loop2": {"loop"}, "owners": {"main"},
		"blind": {"unreadable"}, "started": {"main"}, "worker": {"m2/leader"}}
	machines := map[string]string{}
	step := func(m, id string) (root string, unknown bool, came [][2]string) {
		machines[id] = m
		for _, f := range from[id] {
			came = append(came, [2]string{"m", f})
		}
		if id == "full" {
			root = "full"
		}
		return root, id == "unreadable", came
	}
	books := func(_ context.Context, id string) (string, error) {
		return map[string]string{"started": "full", "kept": "full", "made-unsure": startedFrom + "agent", "owners-unsure": startedFrom + "owners",
			"leader": "full", "made-from-leader": startedFrom + "m2/leader"}[id], nil
	}
	// A task leader's Agent named machine/session (a to-do's origin, where a start came from) is looked up by its bare
	// id, on its machine.
	for session, want := range map[string]string{"agent": "full", "owners": "", "loop": "", "blind": Unsure, "by hand": "", "": "",
		"started": "full", "kept": "full", "made-unsure": "full", "owners-unsure": "", "worker": "full", "made-from-leader": "full", "m2/leader": "full"} {
		if got := VisitorOf(context.Background(), "m", session, step, books); got != want {
			t.Errorf("VisitorOf(%q) = %q, want %q", session, got, want)
		}
	}
	if machines["leader"] != "m2" || machines["m2/leader"] != "" {
		t.Errorf("a task leader's Agent was looked up as %v", machines)
	}
	deep := func(_, id string) (string, bool, [][2]string) { return "", false, [][2]string{{"m", id + "+"}} }
	if VisitorOf(context.Background(), "m", "x", deep, books) != Unsure {
		t.Error("a chain too long to walk does not fail closed")
	}
	unreadable := func(context.Context, string) (string, error) { return "", errors.New("down") }
	if VisitorOf(context.Background(), "m", "owners", step, unreadable) != Unsure {
		t.Error("larkx's books unreadable do not fail closed")
	}
}

// A visitor's call runs only for a tool it may have; while whose it is cannot be told, one that notes a visitor's mark
// waits; a follow-up never watches, fills or posts to the owner's chats or Inbox. The owner's calls are not looked at.
func TestVisitorRefuses(t *testing.T) {
	refused := func(name, args, root string, assistant bool) bool {
		ctx, _, _, r := VisitorCall(context.Background(), name, json.RawMessage(args), assistant, root)
		if requestrole.Visitor(ctx) != root {
			t.Errorf("the call of %s from %q is marked %q", name, root, requestrole.Visitor(ctx))
		}
		return r
	}
	for _, c := range []struct {
		name, args, root string
		agent, want      bool
	}{
		{"mail_list", `{}`, "", false, false},
		{"mail_list", `{}`, "full", false, true},
		{"kb_get", `{}`, Unsure, false, false},
		{"conversation_new", `{}`, "full", false, false},
		{"conversation_new", `{}`, Unsure, false, true},
		{"task_spawn", `{}`, Unsure, true, true},
		{"dispatch_start", `{}`, "full", true, false},
		{"schedule_followup", `{"at":"x","prompt":"p"}`, "full", false, false},
		{"schedule_followup", `{"at":"x","inbox":null}`, "full", false, false},
		{"schedule_followup", `{"wake_on":{"source":"lark","chat":"oc_x"}}`, "full", false, true},
		{"schedule_followup", `{"inbox":"result"}`, "full", false, true},
		{"schedule_followup", `{"inbox_folder":"f"}`, "full", false, true},
		{"schedule_followup", `{"delivery":{"thread":"t"}}`, "full", false, true},
		{"schedule_followup", `not json`, "full", false, true},
		{"schedule_followup", `{"Wake_On":{"source":"lark","chat":"oc_x"}}`, "full", false, true}, // json reads keys case-blind
		{"schedule_followup", `{"INBOX":"every","Inbox_Source":"ceo"}`, "full", false, true},
		{"schedule_followup", `{"Delivery":{"chat_id":"oc_x"}}`, "full", false, true},
		{"schedule_followup", `{"wake_on":null,"Wake_On":{"chat":"oc_x"}}`, "full", false, true}, // the last of a name holds
		{"schedule_followup", `{"Wake_On":{"chat":"oc_x"},"wake_on":null}`, "full", false, false},
		{"schedule_followup", `{"at":"x","wa\u212ae_on":{"chat":"oc_x"}}`, "full", false, true}, // json folds the Kelvin sign to k
	} {
		if got := refused(c.name, c.args, c.root, !c.agent); got != c.want {
			t.Errorf("%s %s from %q: refused %v, want %v", c.name, c.args, c.root, got, c.want)
		}
	}
}
