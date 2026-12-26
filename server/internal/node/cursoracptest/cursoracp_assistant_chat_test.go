//go:build !windows

package cursoracptest_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// assistantChat is an assistant conversation on a simulated cursor-agent.
type assistantChat struct {
	*standaloneHarness
	sid   string
	trace string

	mu    sync.Mutex
	cards []proto.Interaction
	allow bool
}

func startAssistantChat(t *testing.T, home, uuid string, state map[string]any) *assistantChat {
	t.Helper()
	c := &assistantChat{sid: cursor.IDPrefix + uuid, trace: filepath.Join(home, "trace.jsonl")}
	useFakeCursorACP(t, filepath.Join(home, ".cursor"), "normal", uuid, c.trace)
	c.standaloneHarness = startStandaloneCursorNode(t, standaloneOpts{
		home:          home,
		stateSessions: state,
		isAssistant: func(sid string) bool {
			return sid == c.sid || strings.HasPrefix(sid, cursor.AssistantPendingPrefix)
		},
		onInteraction: func(ix proto.Interaction) proto.Resolution {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.cards = append(c.cards, ix)
			return proto.Resolution{Allow: proto.Bool(c.allow)}
		},
	})
	return c
}

func (c *assistantChat) say(params map[string]any) {
	c.t.Helper()
	params["is_main"] = true
	var res struct {
		SessionID string `json:"session_id"`
	}
	c.mustCall("assistant.send", params, &res)
	if res.SessionID != c.sid {
		c.t.Fatalf("assistant.send answered on %q, want %q", res.SessionID, c.sid)
	}
}

func (c *assistantChat) waitStatus(want string) {
	c.t.Helper()
	waitUntil(c.t, 8*time.Second, "conversation "+want, func() bool {
		row := c.findSessionRow(c.sid)
		return row != nil && row.Status == want
	})
}

func (c *assistantChat) waitReply(text string) {
	c.t.Helper()
	waitUntil(c.t, 8*time.Second, "reply "+text, func() bool { return c.replies(text) > 0 })
	c.waitStatus(proto.StatusDone)
}

func (c *assistantChat) replies(text string) int {
	n := 0
	for _, it := range c.sessionItems(c.sid) {
		if it.Role == "assistant" && it.Kind == proto.KindText && strings.Contains(it.Text, text) {
			n++
		}
	}
	return n
}

func (c *assistantChat) answer(allow bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.allow, c.cards = allow, nil
}

func (c *assistantChat) asked() []proto.Interaction {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]proto.Interaction(nil), c.cards...)
}

func (c *assistantChat) launcherNotices() int {
	n := 0
	for _, ev := range c.snapshotNotifies() {
		if ev.Method == "launchers.changed" {
			n++
		}
	}
	return n
}

// The confirmation card decides whether the operation runs: no file is written before or without an Allow, and Read
// only refuses the write whatever the card would say.
func TestCursorAssistantCardStopsTheOperation(t *testing.T) {
	home := shortTempDir(t, "ca-card-")
	c := startAssistantChat(t, home, "a1a1a1a1-1111-4222-8333-444444444444", nil)
	target := filepath.Join(home, "written.txt")
	written := func() bool { _, err := os.Stat(target); return err == nil }

	c.answer(false)
	c.say(map[string]any{"launcher": "cursor", "text": "WRITE_FILE " + target, "permission_mode": proto.ModeDefault, "permission_mode_explicit": true})
	c.waitReply("write refused")
	if cards := c.asked(); len(cards) != 1 || cards[0].Kind != proto.IxPermission || cards[0].SessionID != c.sid {
		t.Fatalf("cards after a refused write = %+v, want one permission card of this conversation", cards)
	}
	if written() {
		t.Fatal("the file was written though the card was refused")
	}

	c.answer(true)
	c.say(map[string]any{"session_id": c.sid, "text": "WRITE_FILE " + target})
	c.waitReply("write done")
	if cards := c.asked(); len(cards) != 1 || !written() {
		t.Fatalf("allowed write: cards=%d written=%v, want 1 and true", len(cards), written())
	}
	for _, ev := range findTrace(t, c.trace, "write_outcome") {
		if ev["option"] == "allow-always" {
			t.Fatal("cursor-agent was given a standing permission")
		}
	}
}

// One conversation over several turns: streaming, stop, a node restart, then on with the same Cursor session.
func TestCursorAssistantStreamsStopsAndSurvivesARestart(t *testing.T) {
	home := shortTempDir(t, "ca-chat-")
	const uuid = "b2b2b2b2-1111-4222-8333-444444444444"
	c := startAssistantChat(t, home, uuid, nil)

	c.say(map[string]any{"launcher": "cursor", "text": "first question"})
	c.waitReply("first question")

	c.mustCall("session.watch", map[string]any{"session_id": c.sid}, nil)
	c.say(map[string]any{"session_id": c.sid, "text": "UNCHECKPOINTED_STREAM_CANCEL turn1"})
	c.waitForSessionDelta(c.sid, "partial-1") // shown while the turn still runs
	c.waitStatus(proto.StatusWorking)
	c.mustCall("session.interrupt", map[string]any{"session_id": c.sid}, nil)
	c.waitStatus(proto.StatusIdle)
	if n := c.replies("partial-1"); n != 1 {
		t.Fatalf("what the stopped turn had said is shown %d times, want once", n)
	}

	c.stop()
	loads := len(findTrace(t, c.trace, "session/load"))
	again := startAssistantChat(t, home, uuid, map[string]any{c.sid: map[string]any{
		"launcher": "cursor", "cwd": filepath.Join(home, ".persona", "assistant"),
		"runtime_assistant": true, "is_main": true, "origin": "user", "origin_known": true,
	}})
	again.say(map[string]any{"session_id": c.sid, "text": "after the restart"})
	again.waitReply("after the restart")
	if got := len(findTrace(t, c.trace, "session/load")); got <= loads {
		t.Fatalf("session/load calls = %d after the restart, want more than %d", got, loads)
	}
	if n := again.replies("first question"); n != 1 {
		t.Fatalf("the first reply is shown %d times after the restart, want once", n)
	}
	if n := len(findTrace(t, c.trace, "session/new")); n != 1 {
		t.Fatalf("Cursor sessions opened = %d, want the one conversation", n)
	}
}

func TestCursorAssistantModelPick(t *testing.T) {
	home := shortTempDir(t, "ca-model-")
	c := startAssistantChat(t, home, "c3c3c3c3-1111-4222-8333-444444444444", nil)
	c.say(map[string]any{"launcher": "cursor", "text": "hello", "model": "auto"})
	c.waitReply("hello")
	c.say(map[string]any{"session_id": c.sid, "text": "on another model", "model": "composer-3"})
	c.waitReply("on another model")
	waitUntil(t, 5*time.Second, "the picked model on the session", func() bool {
		row := c.findSessionRow(c.sid)
		return row != nil && row.Model == "composer-3"
	})
}

// An expired sign-in names the fix and stays with Cursor, both for a new conversation and in the middle of one.
func TestCursorAssistantSignedOut(t *testing.T) {
	t.Cleanup(cursor.SetACPIdleTimeoutForTest(100 * time.Millisecond))
	home := shortTempDir(t, "ca-auth-")
	c := startAssistantChat(t, home, "d4d4d4d4-1111-4222-8333-444444444444", nil)
	c.say(map[string]any{"launcher": "cursor", "text": "signed in"})
	c.waitReply("signed in")

	flag := filepath.Join(home, ".cursor", "signed-out")
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		want[i18n.T(l, "rpc-errors.assistant_cursor_signed_out")] = true
	}
	_, err := c.callRaw("assistant.send", map[string]any{"launcher": "cursor", "text": "new chat"})
	if rpcCodeOf(err) != cursor.CodeACPAuthRequired || !want[err.Error()] {
		t.Fatalf("new chat while signed out: code=%q err=%v", rpcCodeOf(err), err)
	}
	waitUntil(t, 8*time.Second, "the refusal in the running conversation", func() bool {
		if _, err := c.callRaw("assistant.send", map[string]any{"session_id": c.sid, "text": "still there?"}); err != nil {
			return rpcCodeOf(err) == cursor.CodeACPAuthRequired && want[err.Error()]
		}
		for _, it := range c.sessionItems(c.sid) {
			if strings.Contains(it.Text, "cursor-agent login") {
				return true
			}
		}
		return false
	})
	if err := os.Remove(flag); err != nil {
		t.Fatal(err)
	}
	c.say(map[string]any{"session_id": c.sid, "text": "signed in again"})
	c.waitReply("signed in again")
}

// The bridge ends an idle worker after a few minutes, so the sign-in usually expires with no worker running: the send
// then says nothing was delivered (else the hub keeps the message as one that may have gone in), and the conversation
// goes on once signed in.
func TestCursorAssistantSignedOutAfterTheWorkerEnded(t *testing.T) {
	t.Cleanup(cursor.SetACPIdleTimeoutForTest(100 * time.Millisecond))
	home := shortTempDir(t, "ca-cold-")
	c := startAssistantChat(t, home, "f6f6f6f6-1111-4222-8333-444444444444", nil)
	c.say(map[string]any{"launcher": "cursor", "text": "signed in"})
	c.waitReply("signed in")
	// Opening the conversation and prompting it may each have started a worker.
	waitUntil(t, 8*time.Second, "the idle workers to end", func() bool {
		for _, ev := range findTrace(t, c.trace, "spawn") {
			if pid, _ := ev["pid"].(float64); syscall.Kill(int(pid), 0) == nil {
				return false
			}
		}
		return true
	})
	if row := c.findSessionRow(c.sid); row == nil || row.Status != proto.StatusDone {
		t.Fatalf("the conversation after its worker ended = %+v, want still done", row)
	}

	flag := filepath.Join(home, ".cursor", "signed-out")
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := c.callRaw("session.send", map[string]any{"session_id": c.sid, "text": "still there?", "client_msg_id": "cold-1"})
	var refused *rpc.Error
	if !errors.As(err, &refused) || refused.Code != cursor.CodeACPAuthRequired {
		t.Fatalf("send while signed out: %v", err)
	}
	var data struct {
		Delivered string `json:"delivered"`
		Retryable *bool  `json:"retryable"`
	}
	if err := json.Unmarshal(refused.Data, &data); err != nil || data.Delivered != "none" || data.Retryable == nil || *data.Retryable {
		t.Fatalf("refusal data = %s (%v), want delivered none and not retryable", refused.Data, err)
	}

	if err := os.Remove(flag); err != nil {
		t.Fatal(err)
	}
	c.mustCall("session.send", map[string]any{"session_id": c.sid, "text": "signed in again", "client_msg_id": "cold-2"}, nil)
	c.waitReply("signed in again")
	if c.replies("still there?") != 0 {
		t.Fatal("the refused message was sent later")
	}
}

// A sign-in that expires while the worker runs is met by the turn, not by the send: the turn says the same words as the
// refusal, in the language the send named. A send that names none, or one the node does not know, keeps the English
// text it always had. The language never reaches Cursor.
func TestCursorAssistantSignedOutTurnSpeaksTheReadersLanguage(t *testing.T) {
	home := shortTempDir(t, "ca-lang-")
	c := startAssistantChat(t, home, "a7a7a7a7-1111-4222-8333-444444444444", nil)
	c.say(map[string]any{"launcher": "cursor", "text": "signed in"})
	c.waitReply("signed in")
	const english = "Cursor CLI is not signed in. Run `cursor-agent login` on this machine and try again."
	words := func(l i18n.Lang) string { return i18n.T(l, "rpc-errors.assistant_cursor_signed_out") }
	flag := filepath.Join(home, ".cursor", "signed-out")
	for i, tc := range []struct {
		name string
		lang any
		want string
	}{
		{"English", "en", words(i18n.En)},
		{"Chinese", "zh-Hans", words(i18n.ZhHans)},
		{"Japanese", "ja", words(i18n.Ja)},
		{"none, from an older manager", nil, english},
		{"unknown", "tlh", english},
	} {
		if err := os.WriteFile(flag, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		before := len(c.sessionItems(c.sid))
		send := map[string]any{"session_id": c.sid, "text": "still there?", "client_msg_id": fmt.Sprintf("warm-%d", i)}
		if tc.lang != nil {
			send["lang"] = tc.lang
		}
		c.mustCall("session.send", send, nil)
		var got string
		waitUntil(t, 8*time.Second, tc.name+" notice", func() bool {
			for _, it := range c.sessionItems(c.sid)[before:] {
				if it.Role == "assistant" && it.IsError {
					got = it.Text
				}
			}
			return got != ""
		})
		if got != tc.want {
			t.Fatalf("%s: turn says %q, want %q", tc.name, got, tc.want)
		}
		if err := os.Remove(flag); err != nil {
			t.Fatal(err)
		}
		again := fmt.Sprintf("signed in again %d", i)
		c.mustCall("session.send", map[string]any{"session_id": c.sid, "text": again, "client_msg_id": again, "lang": "ja"}, nil)
		c.waitReply(again)
	}
	if spawns := len(findTrace(t, c.trace, "spawn")); spawns != 1 {
		t.Fatalf("cursor-agent was started %d times, want the one worker throughout", spawns)
	}
	for _, ev := range findTrace(t, c.trace, "session/prompt") {
		if text, _ := ev["text"].(string); strings.Contains(text, `"lang"`) || strings.Contains(text, words(i18n.Ja)) {
			t.Fatalf("Cursor was sent the language: %q", text)
		}
	}
}

// The hub keeps a list of what each computer can run. It is told to read it again when the Cursor bridge connects or is
// switched, else it goes on refusing Cursor for assistant chats.
func TestCursorAssistantReadinessIsAnnounced(t *testing.T) {
	home := shortTempDir(t, "ca-ready-")
	c := startAssistantChat(t, home, "e5e5e5e5-1111-4222-8333-444444444444", nil)
	ready := func() bool {
		var res struct {
			Launchers []proto.Launcher `json:"launchers"`
		}
		c.mustCall("launchers.list", map[string]any{}, &res)
		for _, l := range res.Launchers {
			if l.Agent == "cursor" {
				return l.Assistant
			}
		}
		return false
	}
	for _, on := range []bool{false, true} {
		before := c.launcherNotices()
		c.mustCall("node.configure", map[string]any{"cursor_acp": on}, nil)
		waitUntil(t, 5*time.Second, "launchers.changed after the switch", func() bool { return c.launcherNotices() > before })
		for _, ev := range c.snapshotNotifies() {
			if ev.Method == "launchers.changed" && string(ev.Params) != "{}" {
				t.Fatalf("launchers.changed carries %s, want {}", ev.Params)
			}
		}
		if ready() != on {
			t.Fatalf("Cursor assistant capability = %v after cursor_acp=%v", !on, on)
		}
		before = c.launcherNotices()
		c.mustCall("node.configure", map[string]any{"cursor_acp": on}, nil)
		// The node sends the event before it answers node.configure, and the harness reads both in that order.
		if got := c.launcherNotices(); got != before {
			t.Fatalf("an unchanged switch announced the launchers again (%d, was %d)", got, before)
		}
	}
}
