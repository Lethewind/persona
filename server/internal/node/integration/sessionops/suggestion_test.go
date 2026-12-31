package sessionops_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// suggested waits until the list suggests this as the next message, "" nothing.
func (n *testNode) suggested(id, text string) {
	n.t.Helper()
	n.until("the suggestion "+text, func() bool { return n.row(id).Suggestion == text })
}

// The grey words Claude Code shows in an empty input box after a turn are the conversation's suggestion, read off its
// terminal once, until a message goes in or the next turn begins.
func TestSuggestionInATerminal(t *testing.T) {
	const words = "add all three to the README"
	n, h, cwd := claudeTerminal(t, proto.StatusWorking)
	reads := 0
	h.setBeforeAnswer(func(method string, params json.RawMessage) {
		if method == "pane.read" && strings.Contains(string(params), `"ansi"`) {
			reads++ // the terminal answers under its lock
		}
	})
	h.setScreen(claudeScreenFixture(t, "claude-2.1.312-suggestion-171.txt"), claudeScreenFixture(t, "claude-2.1.312-suggestion-171.ansi"))
	is := func(status string) {
		t.Helper()
		h.configureClaude(claudeID, status, cwd)
		n.until("the status "+status, func() bool { return n.row(claudeID).Status == status })
	}
	if got := n.row(claudeID).Suggestion; got != "" {
		t.Fatalf("in the turn: %q", got)
	}
	is(proto.StatusDone)
	n.suggested(claudeID, words)
	h.mu.Lock()
	read := reads
	h.mu.Unlock()
	if read != 1 {
		t.Fatalf("the screen was read %d times", read)
	}
	is(proto.StatusWorking)
	n.suggested(claudeID, "")
	is(proto.StatusDone)
	n.suggested(claudeID, words)
	n.ask("session.send", claudeID, map[string]any{"text": "something else"})
	n.suggested(claudeID, "")
}

// What Claude Code suggests after a turn is shown while somebody looks at the conversation, until its next turn. It is
// not after a turn nobody asked for, while a question waits, for a guest, or when the user wants no suggestions, which
// Claude Code is then told.
func TestSuggestionFromClaude(t *testing.T) {
	quietSkills(t)
	n := startNode(t, nil)
	n.configure()
	claude := n.installClaude(func(*cliRun, string) {})
	begins := func(cwd string, more map[string]any) (string, *cliRun) {
		t.Helper()
		before := len(claude.all())
		params := map[string]any{"launcher": "claude", "cwd": cwd, "text": "hello", "origin_known": true}
		for k, v := range more {
			params[k] = v
		}
		id := startAssistantReplyOf(t, n.call("assistant.send", params)).SessionID
		n.until("the process", func() bool { return len(claude.all()) == before+1 && len(claude.last().users()) == 1 })
		writeClaudeTranscript(t, os.Getenv("HOME"), cwd, id, claudeUserLine(cwd, "hello"))
		return id, claude.last()
	}
	id, run := begins(startAssistantDir(), nil)
	if !slices.ContainsFunc(run.Args, func(arg string) bool { return strings.HasPrefix(arg, "--prompt-suggestions") }) {
		t.Fatalf("started as %q", run.Args)
	}
	marks := 0
	// after has Claude suggest this, and is what the list suggests once the node read it.
	after := func(id string, run *cliRun, text string) string {
		t.Helper()
		marks++
		title := "background " + strings.Repeat("x", marks)
		run.says(map[string]any{"type": "prompt_suggestion", "suggestion": text, "session_id": id})
		run.says(map[string]any{"type": "system", "subtype": "background_tasks_changed", "tasks": []map[string]any{{"task_id": "bg", "task_type": "local_bash", "description": title}}})
		n.until(title, func() bool {
			tasks := n.row(id).Background
			return len(tasks) == 1 && strings.Contains(tasks[0].Description, title)
		})
		return n.row(id).Suggestion
	}
	over := func(id string, run *cliRun) {
		t.Helper()
		run.answers("ok")
		n.until("the turn's end", func() bool { return n.row(id).Status == proto.StatusDone })
	}
	over(id, run)
	if got := after(id, run, "Run the unit tests"); got != "" {
		t.Fatalf("nobody looks: %q", got)
	}
	n.must("session.watch", map[string]any{"session_id": id})
	if got := after(id, run, `"Run the unit tests"`); got != "Run the unit tests" {
		t.Fatalf("somebody looks: %q", got)
	}
	run.says(map[string]any{"type": "command_lifecycle", "command_uuid": "c1", "state": "started"})
	n.suggested(id, "")

	if got := n.ask("assistant.send", id, map[string]any{"text": "look after the tasks", "origin_known": true, "message_source": proto.MessageSource{Kind: proto.SourceSupervision}}); got.result == "" {
		t.Fatalf("%+v", got)
	}
	n.until("the message", func() bool { return len(run.read("look after the tasks")) == 1 })
	over(id, run)
	if got := after(id, run, "Acknowledge update"); got != "" {
		t.Fatalf("after a turn nobody asked for: %q", got)
	}
	if got := n.ask("assistant.send", id, map[string]any{"text": "go on", "origin_known": true}); got.result == "" {
		t.Fatalf("%+v", got)
	}
	n.until("the message", func() bool { return len(run.read("go on")) == 1 })
	over(id, run)
	if got := after(id, run, "Ship it"); got != "Ship it" {
		t.Fatalf("after the owner's: %q", got)
	}
	n.waitsOnCards(id)
	after(id, run, "Blocked")
	n.waitsOnCards()
	if got := n.row(id).Suggestion; got != "Ship it" {
		t.Fatalf("what came while a question waited was kept: %q", got)
	}
	n.must("node.configure", map[string]any{"next_suggestions": false})
	n.suggested(id, "")
	if got := after(id, run, "Still disabled"); got != "" {
		t.Fatalf("no suggestions are wanted: %q", got)
	}
	n.must("node.configure", map[string]any{"next_suggestions": true})

	n.must("assistant.guest_prepare", map[string]any{"dir": ".persona/guest", "claude_md": "# guest"})
	guest, run := begins(os.Getenv("HOME")+"/.persona/guest", map[string]any{"guest": map[string]any{"tools": []string{"mail_search"}}})
	over(guest, run)
	n.must("session.watch", map[string]any{"session_id": guest})
	if got := after(guest, run, "Guest"); got != "" {
		t.Fatalf("a guest: %q", got)
	}
}

// Codex is asked for a suggestion after a turn. A Codex that does not know how is not asked again.
func TestSuggestionFromCodex(t *testing.T) {
	for _, knows := range []bool{true, false} {
		t.Run(map[bool]string{true: "asked", false: "an older one"}[knows], func(t *testing.T) {
			quietSkills(t)
			n := startNode(t, nil)
			n.configure()
			codex := n.installCodex()
			log := writeRollout(t, n.codexHome, codexThread, startAssistantDir())
			codex.finds("thread/start", threadAt(log))
			codex.finds("thread/sample", map[string]any{"sourceTurnId": "turn-1", "responseId": "resp-1", "text": "Run go test next"})
			if !knows {
				codex.finds("thread/sample", noSuchMethod)
			}
			id := n.startCodex(codex, nil)
			n.must("session.watch", map[string]any{"session_id": id})
			codex.ends("turn-1", "completed")
			n.until("Codex to be asked", func() bool { return codex.count("thread/sample") == 1 })
			next := func(turn string) {
				codex.tells("turn/started", map[string]any{"turn": map[string]any{"id": turn, "status": "inProgress"}})
				n.until("the next turn", func() bool { return n.row(id).Status == proto.StatusWorking })
			}
			if knows {
				n.suggested(id, "Run go test next")
				next("turn-2")
				n.suggested(id, "")
				return
			}
			n.until("the turn's end", func() bool { return n.row(id).Status == proto.StatusDone })
			next("turn-2")
			codex.ends("turn-2", "completed")
			n.until("the second turn's end", func() bool { return n.row(id).Status == proto.StatusDone })
			if got := codex.count("thread/sample"); got != 1 || n.row(id).Suggestion != "" {
				t.Fatalf("asked %d times, suggests %q", got, n.row(id).Suggestion)
			}
		})
	}
}

// The same of a thread that an app-server of the user's runs.
func TestSuggestionFromAnAppServer(t *testing.T) {
	n := startNode(t, nil)
	n.writeHistory()
	server := n.startAppServer("shared", "")
	server.says = map[string]any{"thread/sample": map[string]any{"result": map[string]any{"sourceTurnId": "turn-new", "responseId": "resp-1", "text": "Deploy to staging"}}}
	n.configure(server.as("shared"))
	server.joined()
	n.must("session.watch", map[string]any{"session_id": thread})
	if got := n.ask("session.send", thread, map[string]any{"text": "deploy it"}); got.result == "" { // the node joins the thread
		t.Fatalf("%+v", got)
	}
	server.begin("turn-new")
	server.end("turn-new")
	n.suggested(thread, "Deploy to staging")
	server.mu.Lock()
	asked := server.samples
	server.mu.Unlock()
	if asked != 1 {
		t.Fatalf("asked %d times", asked)
	}
	server.begin("turn-r2")
	n.suggested(thread, "")
}
