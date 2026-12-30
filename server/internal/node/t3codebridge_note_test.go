//go:build !node_shard || node_t3codebridge

package node

import (
	"github.com/nwverse/persona/server/internal/node/transcriptindex"

	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// t3codeToolsNote is the line T3 Code writes, with a blank line, in front of a message that came through its command
// line or MCP tools (T3 Code 0.1.11), as its Claude transcript has it.
const t3codeToolsNote = "[T3 Code: this message came through T3 Code's tools, not from the user typing in this chat.]\n\n"

// A message the app sends to a T3 thread on Claude goes with `t3 thread send`, so the thread's Claude transcript has it
// behind T3 Code's tools note. The node ties that line to the send all the same (its client_msg_id: the app's bubble is
// the line), and the line reads as the words that were sent, without the note: Persona has its own record of who sent
// it. A line no send of Persona's is (another tool's, another thread's agent's) keeps the note, the only sign there
// that the owner did not type it.
func TestT3CodeNoteGoesFromTheLineOfAPersonaSend(t *testing.T) {
	const (
		answer = "The build is tidy, from the transcript."
		owner  = "Rename the build step to compile, please"
		other  = "Run the linter on the whole repository"
	)
	sqlite3WithJSON(t)
	f := newFakeT3Code(t)
	f.threads = []map[string]any{
		{"threadId": "thr-1", "projectId": "proj-1", "title": "Tidy the build", "status": "completed",
			"providerInstanceId": "claudeAgent", "model": "claude-opus-5-5", "runtimeMode": "full-access",
			"interactionMode": "default", "latestRunId": "run:thread:thr-1:ordinal:1", "itemCount": 2,
			"updatedAt": "2026-12-04T10:00:00.000Z"},
	}
	useFakeT3Code(t, f)
	db := t3codeStateDBIn(t, filepath.Join(os.Getenv("T3CODE_HOME"), "userdata"))
	t3codeProviderThread(t, db, "thr-1", "claudeAgent", "claudeAgent", sdkSession, 1, 1)
	n, _ := runtimeNode(t)
	t3codeTranscript(t, n, sdkSession, answer)
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EngineT3Code}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.runtimeHost.setT3CodeBridge(false) })
	waitFor(t, "thr-1 listed with its transcript", func() bool { return listed(t, n)["t3code-thr-1"].LastText == answer })

	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": "t3code-thr-1", "text": owner, "client_msg_id": "m-owner"}); err != nil {
		t.Fatal(err)
	}
	line := func(uuid, text string) string {
		content, _ := json.Marshal(text)
		return `{"type":"user","uuid":"` + uuid + `","sessionId":"` + sdkSession + `","entrypoint":"t3-code","cwd":"/code/demo",` +
			`"timestamp":"` + time.Now().UTC().Format(time.RFC3339Nano) + `","message":{"role":"user","content":` + string(content) + `}}`
	}
	appendTranscript(t, n.home, "/code/demo", sdkSession, line("u-owner", t3codeToolsNote+owner), line("u-other", t3codeToolsNote+other))

	var got map[string]proto.Item
	waitFor(t, "both lines read", func() bool {
		raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": "t3code-thr-1", "limit": 20})
		if err != nil {
			t.Fatal(err)
		}
		var page struct {
			Items []proto.Item `json:"items"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		got = map[string]proto.Item{}
		for _, it := range page.Items {
			if it.Role == "user" && it.Kind == proto.KindText {
				got[strings.SplitN(it.ID, "#", 2)[0]] = it
			}
		}
		_, a := got["u-owner"]
		_, b := got["u-other"]
		return a && b
	})
	if it := got["u-owner"]; it.ClientMsgID != "m-owner" || it.Text != owner {
		t.Fatalf("the line of the app's send = %q (client_msg_id %q), want %q tied to m-owner", it.Text, it.ClientMsgID, owner)
	}
	if it := got["u-other"]; it.ClientMsgID != "" || it.Text != t3codeToolsNote+other {
		t.Fatalf("another tool's line = %q (client_msg_id %q), want it as written, tied to no send", it.Text, it.ClientMsgID)
	}
}

// The echo log on its own: a send's line behind T3 Code's note is tied to it, short words and long alike, and served
// without the note; the note goes once (words that themselves start with one keep it, and tagging the served items
// again takes nothing more); a line no send is keeps it.
func TestEchoReadsT3CodeLinesWithoutTheNote(t *testing.T) {
	t0 := time.Now()
	const (
		short  = "继续"
		long   = "Rename the build step to compile, please"
		quoted = t3codeToolsNote + "what the note says"
	)
	var l transcriptindex.EchoLog
	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "A", Text: short, SentAt: t0, AfterSeq: 1})
	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "B", Text: long, SentAt: t0.Add(time.Second), AfterSeq: 1})
	l.Expect(transcriptindex.EchoRecord{SessionID: "s", ClientMsgID: "C", Text: quoted, SentAt: t0.Add(2 * time.Second), AfterSeq: 1})
	items := echoItems(t,
		userLine("old", t0.Add(-time.Minute), "before"),
		userLine("mine1", t0.Add(time.Second), t3codeToolsNote+short),
		userLine("tool", t0.Add(2*time.Second), t3codeToolsNote+"Run the linter"),
		userLine("mine2", t0.Add(3*time.Second), t3codeToolsNote+long),
		userLine("mine3", t0.Add(4*time.Second), t3codeToolsNote+quoted),
	)
	if found := l.Match("s", transcriptindex.EchoInTranscript, items[1:]); len(found) != 3 {
		t.Fatalf("found %+v, want the three sends", found)
	}
	tagged := l.Tag("s", transcriptindex.EchoInTranscript, items)
	sameTags(t, tagged, map[string]string{"mine1#0": "A", "mine2#0": "B", "mine3#0": "C"})
	want := map[string]string{"mine1#0": short, "tool#0": t3codeToolsNote + "Run the linter", "mine2#0": long, "mine3#0": quoted}
	for _, items := range [][]proto.Item{tagged, l.Tag("s", transcriptindex.EchoInTranscript, tagged)} {
		for _, it := range items {
			if w, ok := want[it.ID]; ok && it.Text != w {
				t.Fatalf("%s = %q, want %q", it.ID, it.Text, w)
			}
		}
	}
	if items[1].Text != t3codeToolsNote+short {
		t.Fatalf("the items read were changed in place: %q", items[1].Text)
	}
}
