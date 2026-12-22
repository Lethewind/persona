package platformtest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// VisitorPrivate is the owner's data only the owner's own conversations read (larkxdm/visitor.go), one marker per
// place it is kept: the first five are within reach of the read-only guest tier.
var VisitorPrivate = []string{"VIEW-PRIVATE", "GUESS-PRIVATE", "QUOTE-PRIVATE", "LINK-PRIVATE", "DOC-SENSITIVE", "DECISION-PRIVATE", "RULE-PRIVATE"}

// SeedVisitorKB puts into eng a person whose profile has shared facts and commitments and private views and guesses,
// a sensitive document and a shared one.
func SeedVisitorKB(t testing.TB, eng *kb.Engine, at time.Time) {
	t.Helper()
	if err := eng.Store.PutPerson(&kb.Person{ID: "p1", Name: "Example Person"}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ApplyExtension(kb.KindPerson, "p1", kb.Update{Profile: &kb.PersonProfile{
		Facts:       []kb.ProfileItem{{Text: "FACT-SHARED", Sources: []string{"chats/dm-a"}}},
		Views:       []kb.ProfileItem{{Text: "VIEW-PRIVATE", Sources: []string{"user"}}},
		Inferences:  []kb.ProfileItem{{Text: "GUESS-PRIVATE", Basis: "a guess", Sources: []string{"chats/dm-a"}}},
		Commitments: []kb.ProfileCommitment{{Text: "COMMIT-SHARED", Owes: "user", Sources: []string{"chats/dm-a"}}},
	}}, kb.ExtensionWrite{Extension: "people"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"DOC-SENSITIVE", "DOC-SHARED"} {
		if err := eng.Store.PutItem(&kb.Item{ID: strings.ToLower(id), Kind: kb.KindDoc, Title: id, Sensitive: id == "DOC-SENSITIVE",
			Source: "manual", BodyState: "ready", Content: id + " body", Summary: id + " body", At: at, Seen: at}); err != nil {
			t.Fatal(err)
		}
	}
}

// VisitorTranscript is what session.items answers for the owner's main conversation and an Agent: the shared words of
// each and a private profile line one of them quotes.
func VisitorTranscript(at time.Time) []proto.Item {
	return []proto.Item{{ID: "m1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "OWNER-WORDS", TS: at},
		{ID: "m2", Seq: 2, Role: "assistant", Kind: proto.KindText, TS: at,
			Text: "MAIN-SHARED AGENT-SHARED\n- [用户原话] QUOTE-PRIVATE"}} // i18n-ignore: the marker kb.PrivateProfileLine matches
}

// SeedVisitorStore puts into database the to-do "todo_visitor" and the owner's personal decision and a rule of their
// rulebook "private-rules" (VisitorEntries).
func SeedVisitorStore(t testing.TB, database *db.DB, at time.Time) {
	t.Helper()
	if err := database.CreateTodo(t.Context(), db.TodoRow{ID: "todo_visitor", Title: "TODO-SHARED", ItemType: db.ItemTypeTask, Origin: "owner-main", CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	for _, entry := range VisitorEntries(at) {
		if _, err := database.AppendAssistantEntry(t.Context(), entry); err != nil {
			t.Fatal(err)
		}
	}
}

// VisitorApp is one app call a visitor check answers: the owner's phone (one tool, whose answer is private) and the
// chat a conversation answers in.
type VisitorApp struct {
	App, Method string
	Answer      func(json.RawMessage) (any, error)
}

// VisitorApps are the app calls a visitor check answers.
func VisitorApps() []VisitorApp {
	return []VisitorApp{
		{assistantwire.AppPhone, assistantwire.PhoneTools, func(json.RawMessage) (any, error) {
			return map[string]any{"tools": []proto.Tool{{Name: "phone_contacts_search"}}}, nil
		}},
		{assistantwire.AppPhone, assistantwire.PhoneCall, func(json.RawMessage) (any, error) { return proto.TextResult("PHONE-PRIVATE", false), nil }},
		{assistantwire.AppChannels, assistantwire.ChannelsSend, func(json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil }},
	}
}

// VisitorEntries are the owner's personal decision and a rule of their rulebook "private-rules".
func VisitorEntries(at time.Time) []proto.AssistantEntry {
	entries := []proto.AssistantEntry{
		{ID: "e1", Type: "decision", Text: "DECISION-PRIVATE", Decision: &proto.AssistantEntryDecision{Options: []string{"Yes"}, Selected: []string{"Yes"}}},
		{ID: "e2", Type: "rule", Text: "RULE-PRIVATE", Rule: &proto.AssistantEntryRule{Rulebook: "private-rules", Group: "general", Key: "owner-rule"}},
	}
	for i := range entries {
		e := &entries[i]
		e.Status, e.Trust, e.By, e.At, e.Quote = "active", "user_verbatim", "user", at, "as the owner said"
		e.Source, e.Scope = proto.AssistantEntrySource{Machine: "server", Message: string(e.ID)}, proto.AssistantEntryScope{Personal: true, Executor: "assistant"}
	}
	return entries
}

// VisitorConversation is a conversation a check reaches as its computer does: MCP is its mcp.call, Tools its mcp.tools;
// Todo is the to-do the owner's data has a private link on.
type VisitorConversation struct {
	Who   string
	MCP   func(name, args string) proto.ToolResult
	Tools func() []string
	Todo  string
	// Agent: it is an Agent's session, which has an Agent's tools, not a conversation's.
	Agent bool
	// PersonalMemory says whether the conversation's context gets the owner's personal memory.
	PersonalMemory func() bool
}

// Call is c's mcp.call of name with args (JSON text, or a value written as JSON): the result's text, and whether it is
// an error.
func (c VisitorConversation) Call(name string, args any) (string, bool) {
	in, ok := args.(string)
	if !ok {
		raw, err := json.Marshal(args)
		if err != nil {
			return err.Error(), true
		}
		in = string(raw)
	}
	res := c.MCP(name, in)
	var text strings.Builder
	for _, part := range res.Content {
		text.WriteString(part.Text)
	}
	return text.String(), res.IsError
}

// NodeRequest is what a computer's requests reach (the assistant's NodeRequest).
type NodeRequest func(ctx context.Context, machine, method string, params json.RawMessage) (any, bool, error)

// On is session on the computer "server", a conversation's (assistant) or an Agent's, as it reaches the hub through req
// (mcp.tools, mcp.call); who names it in failures.
func On(t testing.TB, req NodeRequest, who, session string, assistant bool) VisitorConversation {
	return VisitorConversation{Who: who, Todo: "todo_visitor", Agent: !assistant,
		Tools: func() []string { return ToolNames(t, t.Context(), req, "server", session, assistant) },
		MCP: func(name, args string) proto.ToolResult {
			return MCPCall(t, t.Context(), req, "server", session, name, args, assistant)
		}}
}

// ToolNames is what mcp.tools lists to session on machine (a conversation's, assistant, or an Agent's) through req.
func ToolNames(t testing.TB, ctx context.Context, req NodeRequest, machine, session string, assistant bool) []string {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"assistant": assistant, "session_id": session})
	out, handled, err := req(ctx, machine, "mcp.tools", raw)
	if err != nil || !handled {
		t.Fatal(err, handled)
	}
	tools, _ := out.(map[string]any)["tools"].([]proto.Tool)
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

// MCPCall is session's mcp.call of name with args on machine (a conversation's, assistant, or an Agent's) through req;
// it fails the test when the call gets no result.
func MCPCall(t testing.TB, ctx context.Context, req NodeRequest, machine, session, name, args string, assistant bool) proto.ToolResult {
	t.Helper()
	in, err := json.Marshal(map[string]any{"assistant": assistant, "session_id": session, "name": name, "args": json.RawMessage(args)})
	if err != nil {
		t.Fatal(err)
	}
	out, handled, err := req(ctx, machine, "mcp.call", in)
	result, ok := out.(proto.ToolResult)
	if err != nil || !handled || !ok || len(result.Content) == 0 {
		t.Fatalf("%s: handled=%v, result=%+v, error=%v", name, handled, out, err)
	}
	return result
}

// CheckReads checks what c reads of the owner's: every shared marker it can reach, and the private ones only if
// private (the owner's own conversations). A guest has only the read-only tier (kb, Agents and to-dos).
func (c VisitorConversation) CheckReads(t testing.TB, guest, private bool) {
	t.Helper()
	read := func(name, args string, shared ...string) string {
		out, refused := c.Call(name, args)
		for _, w := range shared {
			if refused || !strings.Contains(out, w) {
				t.Errorf("%s %s lost %q (refused %v):\n%s", c.Who, name, w, refused, out)
			}
		}
		return out
	}
	all := read("kb_get", `{"kind":"people","id":"p1"}`, "FACT-SHARED", "COMMIT-SHARED") + read("kb_list", `{"kind":"docs"}`, "DOC-SHARED") +
		read("agent_read", `{"machine":"server","session_id":"agent-1","turns":5}`, "AGENT-SHARED") + read("task_get", `{"id":"`+c.Todo+`"}`, "TODO-SHARED")
	privates := VisitorPrivate[:5]
	if !guest {
		all += read("conversation_read", `{"id":"owner-main","turns":5}`, "MAIN-SHARED") + read("kb_get", `{"kind":"docs","id":"doc-sensitive"}`) +
			read("task_links", `{"id":"`+c.Todo+`","action":"list"}`) + read("decisions_query", `{"scope":{"personal":true}}`) +
			read("rulebook_read", `{"rulebook":"private-rules"}`)
		privates = VisitorPrivate
	}
	for _, p := range privates {
		if strings.Contains(all, p) != private {
			t.Errorf("%s reads %s: %v, want %v:\n%s", c.Who, p, !private, private, all)
		}
	}
}

// visitorAgentClosed are the owner's surfaces an Agent has that a visitor's Agent, and conversation, may not have;
// visitorClosed adds a conversation's. None of them reaches the extensions (VisitorExt), the calendar included.
var (
	visitorAgentClosed = []string{"mail_list", "phone_contacts_search", "kb_folder_read", "kb_agent_read", "file_transfer", "a2a_sessions"}
	visitorClosed      = append(slices.Clip(visitorAgentClosed), "lark_chats", "imessage_chats", "calendar_events", "computer_state",
		"browser_look", "iphone_look", "extx_notes", "persona_settings", "list_places", "save_place", "inbox_folders", "inbox_replay",
		"inbox_reconcile", "message_send", "owner_messages", "task_links", "decisions_query", "rulebook_read", "kb_update")
)

// CheckClosed checks that c, a visitor's conversation or Agent, has only what it keeps: the owner's surfaces are neither
// listed to it nor run for it, none of its calls reaches the extensions (ext's record), and what it keeps is listed.
func (c VisitorConversation) CheckClosed(t testing.TB, ext *VisitorExt) {
	t.Helper()
	closed, kept := visitorClosed, []string{"kb_get", "kb_search", "conversations_list", "conversation_read", "agents_list",
		"agent_read", "task_get", "todo_list", "conversation_new", "conversation_send", "agent_start", "task_plan"}
	if c.Agent {
		closed, kept = visitorAgentClosed, []string{"report_to_supervisor", "todo_decisions"}
	}
	tools := c.CheckRefused(t, ext, closed)
	for _, name := range kept {
		if !slices.Contains(tools, name) {
			t.Errorf("%s lost %s", c.Who, name)
		}
	}
}

// CheckRefused checks that c neither lists nor runs the closed ones (the owner's surfaces CheckClosed names when nil),
// with none of its calls reaching the extensions; it returns what c lists.
func (c VisitorConversation) CheckRefused(t testing.TB, ext *VisitorExt, closed []string) []string {
	t.Helper()
	if closed == nil {
		closed = visitorClosed
	}
	tools, last := c.Tools(), ext.Last()
	for _, name := range closed {
		if slices.Contains(tools, name) {
			t.Errorf("%s lists %s", c.Who, name)
		}
		if out, refused := c.Call(name, noArgs{}); !refused || !strings.Contains(out, "not available in a visitor's conversation") {
			t.Errorf("%s ran %s: %s", c.Who, name, out)
		}
	}
	if ext.Last() != last {
		t.Errorf("%s reached the extensions: %s", c.Who, ext.Last())
	}
	return tools
}

// VisitorBoundary is the conversations of a hub that has the owner's private data VisitorPrivate names: a private-DM
// visitor's (its full session and what it opened) and Agents (what they started), the read-only guest tier, the
// owner's own (main, a Lark chat with the channel origin a visitor's full session has too, and an Agent), a Lark /agent
// and what it opened, and an Inbox one; Ext is the extensions they reach.
type VisitorBoundary struct {
	Ext                                                    *VisitorExt
	Visitors, Agents                                       []VisitorConversation
	Guest, Owner, OwnerAgent, Chat, Lark, LarkChild, Inbox VisitorConversation
}

// Check checks that the visitors and the guest read like an outward conversation, that the visitors and their Agents
// have only what they keep and get none of the owner's personal memory, and that the owner, Lark /agent (and what it
// opened) and the Inbox keep what they had.
func (b VisitorBoundary) Check(t *testing.T) {
	for _, v := range append(slices.Clip(b.Visitors), b.Agents...) {
		t.Run(v.Who, func(t *testing.T) {
			if !v.Agent {
				v.CheckReads(t, false, false)
			}
			v.CheckClosed(t, b.Ext)
			if v.PersonalMemory != nil && v.PersonalMemory() {
				t.Error("it gets the owner's personal memory")
			}
		})
	}
	t.Run(b.Guest.Who, func(t *testing.T) { b.Guest.CheckReads(t, true, false) })
	t.Run("owner, Lark agent and Inbox unchanged", func(t *testing.T) {
		for _, owner := range []VisitorConversation{b.Owner, b.Chat} {
			owner.CheckReads(t, false, true)
			if owner.PersonalMemory != nil && !owner.PersonalMemory() {
				t.Errorf("%s lost the owner's personal memory", owner.Who)
			}
			tools := owner.Tools()
			for _, name := range []string{"mail_list", "persona_settings", "phone_contacts_search", "extx_notes", "list_places", "inbox_folders",
				"imessage_chats", "iphone_look", "calendar_events"} {
				if !slices.Contains(tools, name) {
					t.Errorf("%s lost %s", owner.Who, name)
				}
			}
		}
		for _, c := range []VisitorConversation{b.Owner, b.Chat, b.Lark, b.LarkChild} {
			if out, refused := c.Call("mail_list", noArgs{}); refused || b.Ext.Last() != "mail_list owner=true main=true" {
				t.Errorf("%s mail_list = %s as %q", c.Who, out, b.Ext.Last())
			}
		}
		if tools := b.OwnerAgent.Tools(); !slices.Contains(tools, "mail_list") || !slices.Contains(tools, "phone_contacts_search") {
			t.Errorf("%s lost the owner's mail or phone: %v", b.OwnerAgent.Who, tools)
		}
		if out, refused := b.OwnerAgent.Call("mail_list", noArgs{}); refused || b.Ext.Last() != "mail_list owner=false main=true" {
			t.Errorf("%s mail_list = %s as %q", b.OwnerAgent.Who, out, b.Ext.Last())
		}
		if out, _ := b.Lark.Call("kb_get", personArgs{"people", "p1"}); strings.Contains(out, "VIEW-PRIVATE") || !strings.Contains(out, "FACT-SHARED") {
			t.Errorf("Lark /agent kb_get:\n%s", out)
		}
		if out, _ := b.LarkChild.Call("kb_get", personArgs{"people", "p1"}); !strings.Contains(out, "VIEW-PRIVATE") {
			t.Errorf("what Lark /agent opened reads as outward:\n%s", out)
		}
		if out, refused := b.Inbox.Call("persona_settings", listArgs{"list"}); !refused || strings.Contains(out, "visitor") {
			t.Errorf("Inbox persona_settings = %s", out)
		}
	})
}

// CheckVisitorKeeps checks that a visitor's full session still talks with the owner's main conversation ("owner-main")
// and answers the visitor through reply, its own reviewed tool: sent says how many answers went out.
func CheckVisitorKeeps(t *testing.T, full VisitorConversation, reply string, sent func() int) {
	t.Helper()
	if out, refused := full.Call("conversation_send", sendArgs{"owner-main", "the visitor asks for the status"}); refused {
		t.Errorf("conversation_send: %s", out)
	}
	if !slices.Contains(full.Tools(), reply) {
		t.Errorf("the full session lost %s", reply)
	}
	if out, refused := full.Call(reply, replyArgs{"req_ou_full", "The project is on track."}); refused || sent() != 1 {
		t.Errorf("%s = %s, sent %d", reply, out, sent())
	}
}

// The arguments the checks call tools with.
type (
	noArgs   struct{}
	listArgs struct {
		Action string `json:"action"`
	}
	personArgs struct {
		Of   string `json:"kind"`
		Name string `json:"id"`
	}
	sendArgs struct {
		To   string `json:"id"`
		Text string `json:"text"`
	}
	replyArgs struct {
		Request string `json:"request_id"`
		Text    string `json:"text"`
	}
)

// FailingSettings is a database whose settings keys Unreadable fail to read and Unwritable fail to write.
type FailingSettings struct {
	*db.DB
	Unreadable, Unwritable []string
}

func (f *FailingSettings) Setting(ctx context.Context, key string, out any) (bool, error) {
	if slices.Contains(f.Unreadable, key) {
		return false, errors.New("the database cannot read " + key)
	}
	return f.DB.Setting(ctx, key, out)
}

func (f *FailingSettings) PutSetting(ctx context.Context, key string, v any) error {
	if slices.Contains(f.Unwritable, key) {
		return errors.New("the database cannot write " + key)
	}
	return f.DB.PutSetting(ctx, key, v)
}

// VisitorLiveState is the connectors' live state of the owner's own life: an unread Lark chat that names them, a meeting
// in their calendar soon after at.
func VisitorLiveState(at time.Time) connectorwire.SnapshotData {
	return connectorwire.SnapshotData{
		Chats:    &connectorwire.SnapshotChats{AtMe: []connectorwire.SnapshotChat{{Name: "Board", Unread: 2, Preview: "LARK-UNREAD-PRIVATE"}}},
		Meetings: []connectorwire.SnapshotMeeting{{Start: at.Add(30 * time.Minute), End: at.Add(time.Hour), Title: "CAL-PRIVATE"}},
	}
}

// SeedVisitorAgentNotes puts in the knowledge base in dir the owner's Agent notes every Agent's start is handed.
func SeedVisitorAgentNotes(t testing.TB, dir string) {
	t.Helper()
	notes := filepath.Join(dir, kb.KindProject, "visitor-proj")
	if err := os.MkdirAll(notes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(notes, "agent-notes.md"), []byte("---\nagent_notes:\n  always: true\n---\nAGENT-NOTE-PRIVATE\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// CheckVisitorContext checks that the context each of visitors gets with its turns and after compaction (context
// gives it) has none of the owner's own life (their chats and calendar, notifications, notes about themselves and
// decisions), while the owner's main conversation's has their chats and calendar.
func CheckVisitorContext(t *testing.T, context func(session string) string, owner string, visitors ...string) {
	if got := context(owner); !strings.Contains(got, "LARK-UNREAD-PRIVATE") || !strings.Contains(got, "CAL-PRIVATE") {
		t.Errorf("the owner's context lost their chats or calendar:\n%s", got)
	}
	for _, v := range visitors {
		got := context(v)
		for _, private := range []string{"LARK-UNREAD-PRIVATE", "CAL-PRIVATE", "NOTIF-PRIVATE", "OWNER-NOTES-PRIVATE", "DECISION-PRIVATE"} {
			if strings.Contains(got, private) {
				t.Errorf("%s's context has %s:\n%s", v, private, got)
			}
		}
	}
}

// LoseVisitorMarks drops from conversation session's origin, in the book database keeps under key, the marks that say
// it is a visitor's or not the owner's (as a write that lost them would).
func LoseVisitorMarks(t testing.TB, database *db.DB, key, session string) {
	t.Helper()
	var origins map[string]map[string]any
	if _, err := database.Setting(t.Context(), key, &origins); err != nil || origins[session] == nil {
		t.Fatalf("no origin of %s: %v", session, err)
	}
	delete(origins[session], "dm")
	delete(origins[session], "visitor")
	if err := database.PutSetting(t.Context(), key, origins); err != nil {
		t.Fatal(err)
	}
}
