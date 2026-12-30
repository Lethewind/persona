package node

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit"
)

// A message's send returns once its line is written, without building the session list: with the list unable to be
// built at all (its offline scan held), the send still returns at once, and the list goes out once it can be built.
// Building it twice inside every send held a send up past the manager's 90 s on a computer with a few hundred
// sessions: the message was in, the manager heard a failure and sent it again.
func TestAssistantSendDoesNotWaitForTheList(t *testing.T) {
	old := listPushWait
	listPushWait = 100 * time.Millisecond
	t.Cleanup(func() { listPushWait = old })
	fakeClaudeHome(t, testkit.BusyClaude("2.1.200"))
	n := codexTestNode(t)
	withFakeHub(t, n)
	id, err := n.admitAssistant(context.Background(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "first"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.stopAssistant(id) })
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	cliWait(t, "its init", func() bool {
		return nowOf(p).ClaudeVersion != ""
	})
	building := func() bool {
		return n.listPush.Building()
	}
	waitWithin(t, time.Minute, "the first send's list", func() bool { return !building() })

	offlineCache.Lock() // no list can be built until it is let go
	held := true
	defer func() {
		if held {
			offlineCache.Unlock()
		}
	}()
	done := make(chan error, 1)
	go func() {
		_, err := n.admitAssistant(context.Background(), assistantMessage{id: id, launcher: "claude", text: "second"})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		offlineCache.Unlock()
		held = false
		t.Fatal("the send waited for the session list")
	}
	waitFor(t, "the second message written", func() bool { return strings.Contains(interjectLog(t), "second") })
	if !building() {
		t.Fatal("the send asked for no list: its row would not show it working until the next poll")
	}

	offlineCache.Unlock()
	held = false
	waitWithin(t, time.Minute, "the list asked for by the send to be built and pushed", func() bool { return !building() })
}

// Asks for a list while one is being built fold into one more build: a burst of sends builds two lists, not one each.
func TestNotifySessionsSoonFoldsAsks(t *testing.T) {
	n := codexTestNode(t)
	withFakeHub(t, n)
	offlineCache.Lock()
	for range 20 {
		n.notifySessionsSoon()
	}
	building, again := n.listPush.Building(), n.listPush.Again()
	offlineCache.Unlock()
	if !building || !again {
		t.Fatalf("20 asks during a build: building %v, another after it %v; want one build running and one more after it", building, again)
	}
	waitFor(t, "the builds to end", func() bool {
		return !n.listPush.Building()
	})
}

// A message under a once_id goes in once: the manager tries a relay again under the same id when no answer came in its
// time, and that try writes nothing more and answers with its first send's receipt, as a duplicate. The id is no
// client_msg_id: no line is tied to it (it would read as the owner's). Another goes in as usual; into a busy turn: queued.
// The node says which message each turn of its process runs (session.turn): the first opened turn 1, the relays joined it.
func TestAssistantSendWithAOnceIDGoesOnce(t *testing.T) {
	fakeClaudeHomeBash(t, testkit.LifecycleClaude("2.1.200"))
	n := codexTestNode(t)
	hub := withFakeHub(t, n)
	id, err := n.admitAssistant(context.Background(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "first"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.stopAssistant(id) })
	turns := func() string {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return regexp.MustCompile(`"process":"\w+"`).ReplaceAllString(strings.Join(hub.byEvent["session.turn"], "\n"), `"process":"P"`)
	}
	opened := `{"session_id":"` + id + `","process":"P","turn":1}`
	cliWait(t, "its init, and the turn its first message opened", func() bool { return turns() == opened })
	send := func(text, onceID string, repeat bool) {
		t.Helper()
		params, _ := json.Marshal(map[string]any{"session_id": id, "text": text, "once_id": onceID, "resume_only": true})
		out, err := n.handle(context.Background(), "assistant.send", params)
		if err != nil {
			t.Fatal(err)
		}
		if res := out.(map[string]any); res["session_id"] != id || res["queued"] != true || (res["duplicate"] == true) != repeat {
			t.Fatalf("answered %v, want the conversation %s and queued: true, a repeat's its first send's, duplicate: %v", out, id, repeat)
		}
	}
	send("relayed once", "relay-1", false)
	send("relayed once", "relay-1", true)
	send("relayed once", "relay-1", true)
	send("another one", "relay-2", false)
	waitFor(t, "the other message", func() bool { return strings.Contains(interjectLog(t), "another one") })
	if got := strings.Count(interjectLog(t), "relayed once"); got != 1 {
		t.Fatalf("a message sent three times under one id was written %d times, want once", got)
	}
	if n.echoes.Known(id) {
		t.Fatal("a once_id was recorded to tie a line to: the relayed line would read as the owner's")
	}
	joined := "\n" + `{"session_id":"` + id + `","once_id":"relay-1","process":"P","turn":1,"joined":true}`
	joined += strings.ReplaceAll(joined, "relay-1", "relay-2") // the relays, each once
	cliWait(t, "the relays' reports", func() bool { return turns() == opened+joined })
	p, _ := n.assistantQueueProc(id) // its result, as its stdout would say it, ends the turn
	n.readAssistant(p, strings.NewReader(`{"type":"result","subtype":"success","result":"done"}`+"\n"))
	cliWait(t, "its end", func() bool {
		return turns() == opened+joined+"\n"+`{"session_id":"`+id+`","process":"P","turn":1,"ended":true}`
	})
}

// Normally the list that shows the conversation working goes out before the send answers, as when it was built inside
// the send: the manager drains its queues and counts rounds by the lists it is pushed.
func TestAssistantSendAnswersAfterItsList(t *testing.T) {
	fakeClaudeHome(t, testkit.BusyClaude("2.1.200"))
	n := codexTestNode(t)
	withFakeHub(t, n)
	id, err := n.admitAssistant(context.Background(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "first"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.stopAssistant(id) })
	pushed := func() int {
		return n.listPush.Pushed()
	}
	waitWithin(t, time.Minute, "the first send's list", func() bool {
		return !n.listPush.Building()
	})
	before := pushed()
	if _, err := n.admitAssistant(context.Background(), assistantMessage{id: id, launcher: "claude", text: "second"}); err != nil {
		t.Fatal(err)
	}
	if pushed() == before {
		t.Fatal("the send answered before a list built after its line went out")
	}
}
