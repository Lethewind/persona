package sessionops_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// starts is what the fake Claude noted of each start of conversation id.
func starts(id string) (out []string) {
	raw, _ := os.ReadFile(filepath.Join(os.Getenv("HOME"), "starts"))
	all := strings.Split(string(raw), "\n==\n")
	for _, start := range all[:len(all)-1] { // what follows the last mark is still being written
		if strings.Contains(start, "["+id+"]") {
			out = append(out, start)
		}
	}
	return out
}

// guest starts a guest conversation where the manager keeps its kind, and leaves the transcript Claude Code would.
func (n *testNode) guest(kind string, tools ...string) string {
	n.t.Helper()
	prepare := map[string]any{"dir": ".persona/guest", "claude_md": "# guest"}
	if kind == "meeting" {
		prepare["dir"], prepare["kind"] = ".persona/guest-meeting/0f8fad5b-d9cb-469f-a165-70867728950e", kind
	}
	n.must("assistant.guest_prepare", prepare)
	home := os.Getenv("HOME")
	cwd := filepath.Join(home, prepare["dir"].(string))
	got := n.call("assistant.send", map[string]any{"launcher": "claude", "text": "hello", "cwd": cwd, "config_dir": "legacy",
		"guest": map[string]any{"tools": tools, "kind": kind}})
	var started struct {
		ID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(got.result), &started); err != nil {
		n.t.Fatalf("assistant.send: %+v", got)
	}
	project := filepath.Join(home, ".claude", "projects", regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(cwd, "-"))
	at, id := time.Now().UTC().Format(time.RFC3339), started.ID
	said := fmt.Sprintf(`{"type":"user","uuid":"u","timestamp":%q,"cwd":%q,"message":{"role":"user","content":"hello"}}
{"type":"assistant","uuid":"a","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":%q}]}}
`, at, cwd, at, strings.Repeat("hi ", 1000))
	if err := os.MkdirAll(project, 0o700); err != nil {
		n.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, id+".jsonl"), []byte(said), 0o600); err != nil {
		n.t.Fatal(err)
	}
	return id
}

// A message to a guest conversation no process runs, after a stop or a restart of the node, resumes it as it was
// started: its tools alone, its settings, its profile, its directory. One whose record names no tools starts nothing.
func TestGuestAfterRestart(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	n.startClaude() // leaves the fake Claude there for the guests
	const noGuest, noRoom = "a guest conversation runs on Claude Code only", "this meeting's room lost its record"
	many := strings.Fields("t1 t2 t3 t4 t5 t6 t7 t8 t9")
	guests := map[string]struct{ id, refused string }{
		"extension": {n.guest("", "mail_search"), ""}, "stopped": {n.guest("", "mail_search"), ""}, "early": {n.guest("", "mail_search"), ""},
		"bot_group": {n.guest("bot_group", many...), ""}, "larkx_dm": {n.guest("larkx_dm", many...), ""}, "meeting": {n.guest("meeting", "meeting_lines"), ""},
		"revoked": {n.guest("", "mail_search"), noGuest}, "no tools": {n.guest("", "mail_search"), noGuest}, "no record": {n.guest("", "mail_search"), noGuest},
		"room without tools": {n.guest("meeting", "meeting_lines"), noRoom}, "room without a record": {n.guest("meeting", "meeting_lines"), noRoom},
	}
	send := func(id string) reply { return n.ask("session.send", id, map[string]any{"text": "more"}) }
	resumed := func(t *testing.T, id string, before int, got reply) {
		t.Helper()
		if got.message != "" {
			t.Errorf("session.send: %+v", got)
			return
		}
		n.until("the resumed Claude", func() bool { return len(starts(id)) > before })
		all := starts(id)
		if want := strings.Replace(all[0], "[--session-id] ["+id+"]", "[--resume] ["+id+"]", 1); all[before] != want {
			t.Errorf("resumed as\n%s\nwant\n%s", all[before], want)
		}
	}
	stopped, early := guests["stopped"].id, guests["early"].id
	n.must("session.close", map[string]any{"session_id": stopped})
	resumed(t, stopped, 1, send(stopped))

	loading, held := make(chan struct{}), make(chan reply, 1)
	n.restart(func(saved map[string]any) {
		n.asked = func(method string) {
			if method == "state.load" {
				<-loading
			}
		}
		saved[guests["revoked"].id].(map[string]any)["guest"] = []string{}
		for _, name := range []string{"no tools", "room without tools"} {
			delete(saved[guests[name].id].(map[string]any), "guest")
		}
		delete(saved, guests["no record"].id)
		delete(saved, guests["room without a record"].id)
	})
	go func() { held <- send(early) }()
	<-time.After(time.Second)
	if len(held) != 0 || len(starts(early)) != 1 {
		t.Error("a message was taken before the records were loaded")
	}
	close(loading)
	n.configure()
	resumed(t, early, 1, <-held)
	takes := map[string]bool{} // by the conversation's row: whether it takes messages
	n.until("each guest's row", func() bool {
		n.must("node.configure", map[string]any{"keep_sessions": []string{}}) // looks for transcripts again, as a new process would
		var list struct{ Sessions []proto.Session }
		if err := json.Unmarshal([]byte(n.call("sessions.list", map[string]any{}).result), &list); err != nil {
			t.Fatal(err)
		}
		for _, s := range list.Sessions {
			takes[s.SessionID] = s.Capabilities != nil && s.Capabilities.Send
		}
		for _, g := range guests {
			if _, listed := takes[g.id]; !listed {
				return false
			}
		}
		return true
	})
	for name, g := range guests {
		t.Run(name, func(t *testing.T) {
			if want := g.refused == ""; takes[g.id] != want && g.refused != noRoom {
				t.Errorf("its row takes messages: %v, want %v", takes[g.id], want)
			}
			before := len(starts(g.id))
			got := send(g.id)
			if g.refused == "" && name != "early" {
				resumed(t, g.id, before, got)
			} else if g.refused != "" && (!strings.Contains(got.message, g.refused) || len(starts(g.id)) != before) {
				t.Errorf("session.send: %+v, want %q and nothing started", got, g.refused)
			}
		})
	}
}
