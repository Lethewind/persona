//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
)

// userMessages are the texts of the messages written to a Claude process's stdin, one per message: the context block
// and the user's words in it.
func userMessages(in *stdinBuf) []string {
	var out []string
	for line := range strings.SplitSeq(strings.TrimSpace(in.String()), "\n") {
		var msg struct {
			Type    string `json:"type"`
			Message struct {
				Content []struct{ Text string } `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &msg) != nil || msg.Type != "user" {
			continue
		}
		var texts []string
		for _, c := range msg.Message.Content {
			texts = append(texts, c.Text)
		}
		out = append(out, strings.Join(texts, "\n"))
	}
	return out
}

// hubAnswers makes the fake hub answer assistant.context from list, one answer per read in order (the last one for any
// more), and says how many reads there were.
func hubAnswers(fh *fakeHub, list ...map[string]any) (reads func() int) {
	var mu sync.Mutex
	n := 0
	fh.mu.Lock()
	fh.onContext = func(context.Context) {
		mu.Lock()
		i := min(n, len(list)-1)
		n++
		mu.Unlock()
		fh.mu.Lock()
		fh.context = list[i]
		fh.mu.Unlock()
	}
	fh.mu.Unlock()
	return func() int { mu.Lock(); defer mu.Unlock(); return n }
}

// The production path, cache boundary included: what the hub answers for each message is the snapshot with the live
// recently notified line. The line goes in the message after the notification (one block of changes), nothing is
// written to the process but the messages, the process stays the one it was started as (its system prompt is
// whatever it started with), and the messages already sent are byte for byte as they were (#20904).
func TestRecentlyNotifiedLineGoesInTheNextMessageAndNothingElseMoves(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	line := notifiedLine(prompts.SnapshotNotified{At: snapNow, Level: "P1", Title: "Deploy finished"})
	reads := hubAnswers(fh,
		map[string]any{"text": snapA, "revision": 100},
		map[string]any{"text": strings.Replace(snapA, "15:04", "15:09", 1) + "\n" + line, "revision": 200},
		map[string]any{"text": strings.Replace(snapA, "15:04", "15:10", 1) + "\n" + line, "revision": 300},
	)
	in := &stdinBuf{}
	p := viewErrorsClaude(t, n, in)
	send := func(text string) {
		t.Helper()
		if _, err := n.assistantSend(context.Background(), testThread, p.cwd, "claude", text, nil, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	send("first")
	afterFirst := in.String()
	send("second")
	afterSecond := in.String()
	send("third")
	msgs := userMessages(in)
	if len(msgs) != 3 || reads() < 3 {
		t.Fatalf("%d messages, %d reads:\n%s", len(msgs), reads(), in.String())
	}
	if !strings.HasPrefix(afterSecond, afterFirst) || !strings.HasPrefix(in.String(), afterSecond) {
		t.Fatal("a message already sent changed")
	}
	if strings.Contains(msgs[0], "最近通知过用户的") || strings.Contains(msgs[0], "Deploy finished") {
		t.Errorf("the first message already lists it:\n%s", msgs[0])
	}
	if !strings.Contains(msgs[1], `"Deploy finished"`) || !strings.Contains(msgs[1], "- 最近通知过用户的") {
		t.Errorf("the message after the notification does not carry it:\n%s", msgs[1])
	}
	if strings.Contains(msgs[1], "在线的电脑") {
		t.Errorf("the second message repeats what did not change:\n%s", msgs[1])
	}
	if strings.Contains(msgs[2], "Deploy finished") {
		t.Errorf("the third message repeats the line, unchanged:\n%s", msgs[2])
	}
	n.mu.Lock()
	same, rev := n.processes.Session(testThread) == p, n.ctxRev[testThread]
	n.mu.Unlock()
	if !same || p.cmd == nil || rev != 300 {
		t.Errorf("process replaced (%v) or the last revision %d is not 300", !same, rev)
	}
}

// Sends to one conversation overlap: each asks for its context before it waits for the conversation's turn. When the
// answer of the one that goes second was read before the first one's, sending it as it is would bring back what the
// first took away; the node asks again (#20904).
func TestAnOlderContextAnswerArrivingLateIsNotSent(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	line := notifiedLine(prompts.SnapshotNotified{At: snapNow, Level: "P1", Title: "Deploy finished"})
	reads := hubAnswers(fh,
		map[string]any{"text": snapA + "\n" + line, "revision": 100},                                       // message 1: it is listed
		map[string]any{"text": strings.Replace(snapA, "15:04", "15:30", 1), "revision": 200},               // message 2 (B): it aged out
		map[string]any{"text": strings.Replace(snapA, "15:04", "15:20", 1) + "\n" + line, "revision": 150}, // message 3 was read before B's, and comes after it
		map[string]any{"text": strings.Replace(snapA, "15:04", "15:31", 1), "revision": 300},               // the node asks again
	)
	in := &stdinBuf{}
	p := viewErrorsClaude(t, n, in)
	for _, text := range []string{"one", "two", "three"} {
		if _, err := n.assistantSend(context.Background(), testThread, p.cwd, "claude", text, nil, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	msgs := userMessages(in)
	if len(msgs) != 3 {
		t.Fatalf("%d messages:\n%s", len(msgs), in.String())
	}
	if !strings.Contains(msgs[0], "Deploy finished") {
		t.Fatalf("the first message does not list it:\n%s", msgs[0])
	}
	if !strings.Contains(msgs[1], "最近通知过用户的") || strings.Contains(msgs[1], "Deploy finished") {
		t.Errorf("the second message does not tell the line is gone:\n%s", msgs[1])
	}
	if strings.Contains(msgs[2], "Deploy finished") {
		t.Errorf("the older answer was sent and brought the expired notification back:\n%s", msgs[2])
	}
	if !strings.Contains(msgs[2], "15:31") {
		t.Errorf("the third message was not made from the newer answer:\n%s", msgs[2])
	}
	if got := reads(); got != 4 {
		t.Errorf("%d reads, want 4 (the stale one asked again)", got)
	}
	n.mu.Lock()
	rev := n.ctxRev[testThread]
	n.mu.Unlock()
	if rev != 300 {
		t.Errorf("revision %d, want 300", rev)
	}
}

// An answer with no revision (an older hub) is never held back, and an equal or newer one goes as it is.
func TestContextOlder(t *testing.T) {
	n := assistantNode(t)
	n.ctxRev = map[string]int64{"c": 100}
	for _, tc := range []struct {
		rev  int64
		want bool
	}{{0, false}, {99, true}, {100, false}, {101, false}} {
		if got := n.contextOlder("c", contextAnswer{Revision: tc.rev}); got != tc.want {
			t.Errorf("revision %d: older = %v, want %v", tc.rev, got, tc.want)
		}
	}
	if n.contextOlder("other", contextAnswer{Revision: 1}) {
		t.Error("a conversation that has been sent nothing has no newer snapshot")
	}
}
