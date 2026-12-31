package sessionops_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/node"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	compactAssistant = "assistant.compact"
	handoffAssistant = "assistant.handoff"
)

// compacts is an assistant conversation of the Antigravity plugin, on a node whose manager answers each message with a
// snapshot of the owner's context.
type compacts struct {
	*testNode
	agy  *pluginConn
	caps map[string]bool
	id   string
	rev  int64

	mu   sync.Mutex
	says func(method string, params json.RawMessage) (any, error) // the plugin's answers; nil accepts everything
}

const compactsNative = "11111111-2222-3333-4444-555555555555"

func newCompacts(t *testing.T) *compacts {
	t.Helper()
	return newCompactsWith(t, nil)
}

// newCompactsWith is newCompacts with a plugin that declares more.
func newCompactsWith(t *testing.T, more map[string]bool) *compacts {
	t.Helper()
	caps := map[string]bool{"driver_spi": false, "start": true, "send": true, "interrupt": true, "assistant": true}
	maps.Copy(caps, more)
	c := &compacts{testNode: startNode(t, nil), id: "agy-" + compactsNative}
	c.answers = func(method string, _ json.RawMessage) (any, bool) {
		return map[string]string{"text": "- Example snapshot"}, method == "assistant.context"
	}
	c.configure()
	c.caps = caps
	c.connectAgain()
	return c
}

// connectAgain is the plugin connecting to the node, with the conversation at rest.
func (c *compacts) connectAgain() {
	c.t.Helper()
	c.agy = c.connect(plugin{id: "agy", caps: c.caps,
		answer: func(_ *pluginConn, method string, params json.RawMessage) (any, error) {
			c.mu.Lock()
			says := c.says
			c.mu.Unlock()
			if says == nil {
				return map[string]any{"ok": true}, nil
			}
			return says(method, params)
		}})
	c.shows(proto.StatusIdle, 1, "")
}

func (c *compacts) answer(says func(method string, params json.RawMessage) (any, error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.says = says
}

// shows has the plugin list the conversation and waits until the node read that list, by a second conversation in it.
func (c *compacts) shows(status string, rev int64, turnError string) {
	c.t.Helper()
	c.rev++
	mark := fmt.Sprintf("list %d", c.rev)
	dir := startAssistantDir()
	c.agy.tell("runtime.sessions", map[string]any{"sessions": []proto.Session{
		{SessionID: c.id, Cwd: dir, Status: status, Rev: rev, TurnError: turnError},
		{SessionID: "agy-mark", Cwd: dir, Status: proto.StatusIdle, Title: mark, Rev: c.rev},
	}})
	c.untilRow(mark, "agy-mark", func(s proto.Session) bool { return s.Title == mark })
}

// row is the conversation as the manager reads it now.
func (n *testNode) row(id string) proto.Session {
	n.t.Helper()
	var list struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if have := n.call("sessions.list", map[string]any{}); json.Unmarshal([]byte(have.result), &list) != nil {
		n.t.Fatalf("sessions.list: %+v", have)
	}
	for _, s := range list.Sessions {
		if s.SessionID == id {
			return s
		}
	}
	return proto.Session{}
}

func (c *compacts) untilCompaction(state, failure string) {
	c.t.Helper()
	c.until("the compaction to be "+state, func() bool {
		got := c.row(c.id).Compaction
		return got != nil && got.State == state && got.FinishedAt != nil && got.Error == failure
	})
}

func (c *compacts) say(text string) reply {
	return c.ask("assistant.send", c.id, map[string]any{"text": text, "origin_known": true})
}

// tells sends the conversation a message that the plugin takes at once.
func (c *compacts) tells(text string) {
	c.t.Helper()
	took(c.t, c.say(text))
}

func took(t *testing.T, have reply) {
	t.Helper()
	if out := startAssistantReplyOf(t, have); out.Queued {
		t.Fatalf("the message was queued: %+v", have)
	}
}

func refusedWith(t *testing.T, have reply, code string) {
	t.Helper()
	if have.code != code {
		t.Fatalf("the manager read %+v, want %s", have, code)
	}
}

// A compaction is one /compact to the plugin. It runs until the plugin's list says the turn is over, and the message
// after it takes the context along again.
func TestCompactPlugin(t *testing.T) {
	for _, c := range []struct {
		name, turnError, state string
		sawWorking             bool
	}{
		{"done", "", proto.CompactionDone, true},
		{"fast", "", proto.CompactionDone, false},
		{"failed", "Compaction failed", proto.CompactionFailed, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := newCompacts(t)
			n.tells("First message")
			n.shows(proto.StatusWorking, 2, "")
			n.shows(proto.StatusDone, 3, "")
			before := len(n.agy.asked(send))
			read(t, n.ask(compactAssistant, n.id, nil), delivered)
			sends := n.agy.asked(send)[before:]
			if len(sends) != 1 {
				t.Fatalf("the plugin was asked %d times: %v", len(sends), sends)
			}
			sentFields(t, sends[0], map[string]any{"session_id": n.id, "text": "/compact", "assistant": true})
			if began := n.row(n.id).Compaction; began == nil || began.State != proto.CompactionRunning || began.StartedAt.IsZero() {
				t.Fatalf("running compaction: %+v", began)
			}
			refusedWith(t, n.ask(compactAssistant, n.id, nil), "compacting")
			if c.sawWorking {
				n.shows(proto.StatusWorking, 4, "")
			}
			n.shows(proto.StatusDone, 4, c.turnError)
			n.untilCompaction(c.state, c.turnError)
			n.tells("Next message")
			if sends = n.agy.asked(send); !strings.Contains(sends[len(sends)-1], "Example snapshot") {
				t.Fatalf("the next message omits the context snapshot: %s", sends[len(sends)-1])
			}
		})
	}
}

func TestCompactPluginRefusals(t *testing.T) {
	n := newCompacts(t)
	refusedWith(t, n.ask(compactAssistant, n.id, map[string]any{"only_running": true}), "not_running")
	n.shows(proto.StatusWorking, 2, "")
	refusedWith(t, n.ask(compactAssistant, n.id, nil), "busy")
	n.shows(proto.StatusIdle, 3, "")
	if sends := n.agy.asked(send); len(sends) != 0 {
		t.Fatalf("refused compaction sent input: %s", sends)
	}
	n.answer(func(string, json.RawMessage) (any, error) {
		return nil, &rpc.Error{Code: "not_found", Message: "Conversation not found"}
	})
	refusedWith(t, n.ask(compactAssistant, n.id, nil), "not_found")
	if got := n.row(n.id).Compaction; got == nil || got.State != proto.CompactionFailed || got.FinishedAt == nil {
		t.Fatalf("failed compaction: %+v", got)
	}
}

func TestCompactPluginWaitsForTheSendBeforeIt(t *testing.T) {
	n := newCompacts(t)
	started, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	n.answer(func(method string, params json.RawMessage) (any, error) {
		if method == send && strings.Contains(string(params), `"text":"First message"`) {
			close(started)
			<-release
		}
		return nil, nil
	})
	said, compacted := make(chan reply, 1), make(chan reply, 1)
	go func() { said <- n.say("First message") }()
	select {
	case <-started:
	case have := <-said:
		t.Fatalf("the send ended before it reached the plugin: %+v", have)
	case <-time.After(patience):
		t.Fatal("the send did not reach the plugin")
	}
	go func() { compacted <- n.ask(compactAssistant, n.id, nil) }()
	select {
	case have := <-compacted:
		t.Fatalf("the compaction overtook an unacknowledged send: %+v", have)
	case <-time.After(100 * time.Millisecond):
	}
	letGo()
	took(t, <-said)
	refusedWith(t, <-compacted, "busy") // the plugin has not listed the turn yet
	if sends := n.agy.asked(send); len(sends) != 1 || !strings.Contains(sends[0], "Example snapshot") {
		t.Fatalf("first message: %s", sends)
	}
	n.shows(proto.StatusDone, 2, "")
	read(t, n.ask(compactAssistant, n.id, nil), delivered)
	refusedWith(t, n.say("While compacting"), "compacting")
	if have := n.ask(interrupt, n.id, nil); have.code != "" {
		t.Fatalf("interrupt during compaction: %+v", have)
	}
	if asked := n.agy.asked(interrupt); len(asked) != 1 {
		t.Fatalf("the plugin was interrupted %d times", len(asked))
	}
	n.shows(proto.StatusDone, 3, "")
	n.untilCompaction(proto.CompactionDone, "")
	n.tells("After compaction")
	if sends := n.agy.asked(send); len(sends) != 3 || !strings.Contains(sends[2], "Example snapshot") {
		t.Fatalf("the next turn must resend the snapshot: %s", sends)
	}
}

// The plugin only queued the command: when it ends is not known, so it counts as failed, and as it may run yet the
// context goes along again.
func TestCompactPluginQueued(t *testing.T) {
	n := newCompacts(t)
	n.tells("First message")
	n.shows(proto.StatusDone, 2, "")
	n.answer(func(string, json.RawMessage) (any, error) { return map[string]bool{"queued": true}, nil })
	have := n.ask(compactAssistant, n.id, nil)
	refusedWith(t, have, "compaction_queued")
	n.shows(proto.StatusDone, 3, "")
	if got := n.row(n.id).Compaction; got == nil || got.State != proto.CompactionFailed || got.Error != have.message {
		t.Fatalf("the queued command was not tracked as failed: %+v", got)
	}
	n.answer(nil)
	n.tells("Next message")
	if sends := n.agy.asked(send); !strings.Contains(sends[len(sends)-1], "Example snapshot") {
		t.Fatalf("the queued command might run, so the snapshot must be sent again: %s", sends[len(sends)-1])
	}
}

// A conversation the plugin does not list is claimed first, unless only a running one was asked for.
func TestCompactPluginClaimsAnUnlistedConversation(t *testing.T) {
	const id = "agy-" + compactsNative
	saved := map[string]any{}
	n := startNodeWithPrep(t, nil, saved, func(data string) {
		saved[id] = map[string]any{"cwd": filepath.Join(data, "assistant"), "launcher": "agy"}
	})
	n.configure()
	agy := n.connect(plugin{id: "agy", caps: map[string]bool{"driver_spi": false, "start": true, "send": true, "interrupt": true, "assistant": true}})
	refusedWith(t, n.ask(compactAssistant, id, map[string]any{"only_running": true}), "not_running")
	if len(agy.asked("session.items")) != 0 || len(agy.asked(send)) != 0 {
		t.Fatal("only-running compaction asked the plugin")
	}
	read(t, n.ask(compactAssistant, id, nil), delivered)
	if len(agy.asked("session.items")) != 1 || len(agy.asked(send)) != 1 {
		t.Fatalf("the unlisted conversation was asked for %d times and sent %d messages", len(agy.asked("session.items")), len(agy.asked(send)))
	}
}

// Only the plugin that runs the conversation can say its compaction is over; a list that lags behind changes nothing,
// before it or after it.
func TestCompactPluginSettledByItsEvent(t *testing.T) {
	for _, c := range []struct{ name, failure, state string }{
		{"done", "", proto.CompactionDone},
		{"failed", "upstream compaction failed", proto.CompactionFailed},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := newCompacts(t)
			other := n.connect(plugin{id: "other", caps: map[string]bool{"driver_spi": false, "start": true, "send": true, "interrupt": true, "assistant": true}})
			read(t, n.ask(compactAssistant, n.id, nil), delivered)
			n.shows(proto.StatusUnknown, 1, "")
			if got := n.row(n.id).Compaction; !got.Running() {
				t.Fatalf("a list without a status ended the compaction: %+v", got)
			}
			other.tell("session.compaction.settled", map[string]any{"session_id": n.id, "error": "spoofed"})
			other.lists("other-1", proto.StatusIdle, 1)
			if got := n.row(n.id).Compaction; !got.Running() {
				t.Fatalf("another plugin ended the compaction: %+v", got)
			}
			settled := map[string]any{"session_id": n.id}
			if c.failure != "" {
				settled["error"] = c.failure
			}
			n.agy.tell("session.compaction.settled", settled)
			n.untilRow("the compaction to be pushed as settled", n.id, func(s proto.Session) bool {
				return s.Compaction != nil && s.Compaction.State == c.state && s.Compaction.Error == c.failure
			})
			n.untilCompaction(c.state, c.failure)
			n.shows(proto.StatusUnknown, 1, "")
			if got := n.row(n.id).Compaction; got == nil || got.State != c.state || got.Error != c.failure {
				t.Fatalf("the compaction changed after a late list: %+v", got)
			}
			n.tells("After settled")
		})
	}
}

// A compaction the user asked for shows the turn it is.
func TestCompactPluginShowsWorking(t *testing.T) {
	n := newCompacts(t)
	n.shows(proto.StatusDone, 5, "")
	read(t, n.ask(compactAssistant, n.id, nil), delivered)
	n.shows(proto.StatusWorking, 5, "")
	during := n.row(n.id)
	if during.Compaction == nil || during.Compaction.State != proto.CompactionRunning {
		t.Fatalf("expected a running compaction: %+v", during.Compaction)
	}
	if during.Status != proto.StatusWorking {
		t.Fatalf("explicit compaction status = %q, want %q", during.Status, proto.StatusWorking)
	}
	n.shows(proto.StatusDone, 6, "")
	n.untilCompaction(proto.CompactionDone, "")
}

func (c *compacts) handoff(more map[string]any) node.Handoff {
	c.t.Helper()
	have := c.ask(handoffAssistant, c.id, more)
	var got node.Handoff
	if have.result == "" || json.Unmarshal([]byte(have.result), &got) != nil {
		c.t.Fatalf("assistant.handoff: %+v", have)
	}
	return got
}

func (c *compacts) hasItems(items ...proto.Item) {
	if items == nil {
		items = []proto.Item{}
	}
	c.answer(func(string, json.RawMessage) (any, error) { return map[string]any{"items": items}, nil })
}

func TestHandoffFromAPlugin(t *testing.T) {
	n := newCompacts(t)
	n.hasItems(
		proto.Item{Seq: 1, Kind: proto.KindText, Role: "user", Text: "<persona-context kind=\"snapshot\">Snapshot</persona-context>\n\nQuestion"},
		proto.Item{Seq: 2, Kind: proto.KindToolResult, Role: "assistant", Text: "Tool output"},
		proto.Item{Seq: 3, Kind: proto.KindText, Role: "assistant", Text: "Answer"},
		proto.Item{Seq: 4, Kind: proto.KindText, Role: "user", Text: "<persona-context>Internal context</persona-context>"},
	)
	want := node.Handoff{Recent: []node.HandoffTurn{{Role: "user", Text: "Question"}, {Role: "assistant", Text: "Answer"}}}
	if got := n.handoff(nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("handoff %+v, want %+v", got, want)
	}
	pages := n.agy.asked("session.items")
	var page struct {
		SessionID string `json:"session_id"`
		Limit     int    `json:"limit"`
	}
	if len(pages) != 1 || json.Unmarshal([]byte(pages[0]), &page) != nil || page.SessionID != n.id || page.Limit != 400 {
		t.Fatalf("pages asked of the plugin: %s", pages)
	}
}

// writeAgyLog writes a file of the conversation's Antigravity log and returns its path.
func writeAgyLog(t *testing.T, name, lines string) string {
	t.Helper()
	path := filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli", "brain", compactsNative, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// checkpoint is one line of that log: the summary a compaction left.
func checkpoint(summary string) string {
	return fmt.Sprintf(`{"step_index":0,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-11-30T10:00:00Z","content":%q}`+"\n", summary)
}

// handoffSummaryMaxBytes is as much of a summary as a handoff carries.
const handoffSummaryMaxBytes = 24 << 10

// The latest checkpoint in Antigravity's log is the summary; what was said after it follows.
func TestHandoffTakesTheLatestAgyCheckpoint(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n := newCompacts(t)
	path := writeAgyLog(t, agytranscript.TranscriptPath, strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-11-30T10:00:00Z","content":"Old request"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T10:00:01Z","content":"Old answer"}`,
		`{"step_index":2,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-11-30T10:00:02Z","content":"Older checkpoint summary"}`,
		`{"step_index":3,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-11-30T10:00:03Z","content":"Middle request"}`,
		`{"step_index":4,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-11-30T10:00:04Z","content":"  # Latest summary\nOpen work: finish PR.  "}`,
		`{"step_index":5,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-11-30T10:00:05Z","content":"Recent question"}`,
		`{"step_index":6,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T10:00:06Z","content":"Recent answer"}`,
	}, "\n")+"\n")
	n.hasItems(
		proto.Item{Seq: 1, Kind: proto.KindText, Role: "user", Text: "Old request"},
		proto.Item{Seq: 2, Kind: proto.KindText, Role: "assistant", Text: "Old answer"},
		proto.Item{Seq: 3, Kind: proto.KindNotice, Role: "system", Text: transcript.CompactedNotice, Compact: &proto.Compact{PreTokens: 1000}},
		proto.Item{Seq: 4, Kind: proto.KindText, Role: "user", Text: "Middle request"},
		proto.Item{Seq: 5, Kind: proto.KindNotice, Role: "system", Text: transcript.CompactedNotice, Compact: &proto.Compact{PreTokens: 2000}},
		proto.Item{Seq: 6, Kind: proto.KindText, Role: "user", Text: "Recent question"},
		proto.Item{Seq: 7, Kind: proto.KindText, Role: "assistant", Text: "Recent answer"},
	)
	want := node.Handoff{
		NativeSessionID: compactsNative, TranscriptPath: path,
		Summary: "# Latest summary\nOpen work: finish PR.",
		Recent:  []node.HandoffTurn{{Role: "user", Text: "Recent question"}, {Role: "assistant", Text: "Recent answer"}},
	}
	if got := n.handoff(map[string]any{"include_reference": true}); !reflect.DeepEqual(got, want) {
		t.Fatalf("handoff = %+v, want %+v", got, want)
	}
}

// A summary Antigravity cut in its log is read from the full export beside it.
func TestHandoffRestoresACutAgyCheckpoint(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n := newCompacts(t)
	middle := strings.Repeat("checkpoint detail ", 300)
	full := "Header\n" + middle + "\nFooter"
	cut := checkpoint(fmt.Sprintf("Header\n<truncated %d bytes>\nFooter", len(middle)+2))
	writeAgyLog(t, agytranscript.TranscriptPath, strings.TrimSuffix(cut, "}\n")+`,"truncated_fields":["content"]}`+"\n")
	writeAgyLog(t, agytranscript.FullTranscriptPath, checkpoint(full))
	n.hasItems()
	if got := n.handoff(nil); got.Summary != full {
		t.Fatalf("the cut checkpoint was not restored from the full export: got len=%d want len=%d", len(got.Summary), len(full))
	}
}

func handoffOfLog(t *testing.T, lines string, items ...proto.Item) node.Handoff {
	t.Helper()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n := newCompacts(t)
	writeAgyLog(t, agytranscript.TranscriptPath, lines)
	n.hasItems(items...)
	return n.handoff(nil)
}

func withinBounds(t *testing.T, got node.Handoff) {
	t.Helper()
	if len(got.Summary) == 0 || len(got.Summary) > handoffSummaryMaxBytes || !utf8.ValidString(got.Summary) {
		t.Fatalf("handoff summary violated bounds: bytes=%d valid=%v", len(got.Summary), utf8.ValidString(got.Summary))
	}
}

// A summary too long for a handoff keeps its core, whole when that fits, and ends in valid UTF-8.
func TestHandoffClipsAnAgySummary(t *testing.T) {
	t.Run("plain text", func(t *testing.T) {
		got := handoffOfLog(t, checkpoint(strings.Repeat("界", 9000))) // 27,000 UTF-8 bytes
		withinBounds(t, got)
		if !strings.HasSuffix(got.Summary, "…") {
			t.Fatal("the over-limit checkpoint does not say it was cut")
		}
	})
	t.Run("user requests before the core", func(t *testing.T) {
		var reqs strings.Builder
		reqs.WriteString("# Resuming from a compaction\n\n# User Requests\n")
		reqs.WriteString("The following were user requests from the truncated conversation in chronological order:\n")
		for i := 1; i <= 10; i++ {
			fmt.Fprintf(&reqs, "%d. Request %d %s\n", i, i, strings.Repeat("verbose user context ", 110))
		}
		// ~23 KB of leading user requests + ~3.8 KB of core summary exceeds the shared 24 KiB ceiling.
		core := "<summary>\n## Decisions\n" + strings.Repeat("Keep protocol backward compatible.\n", 80) +
			"\n## Active Tasks\n- Verify handoff summary ordering.\n\n## Next Steps\n- Ship regression test.\n</summary>"
		whole := reqs.String() + "\n" + core + "\n\n# Conversation Logs\n- /tmp/example/transcript.jsonl\n"
		if len(whole) <= handoffSummaryMaxBytes {
			t.Fatalf("test fixture too small: %d bytes", len(whole))
		}
		got := handoffOfLog(t, checkpoint(whole))
		withinBounds(t, got)
		if !strings.HasPrefix(got.Summary, core) {
			t.Fatalf("core <summary> was not placed intact at the beginning (got len=%d)", len(got.Summary))
		}
		if !strings.Contains(got.Summary, "Ship regression test.") {
			t.Fatal("the end of <summary> was lost")
		}
		if !strings.Contains(got.Summary, "# User Requests\n") || !strings.Contains(got.Summary, "10. Request 10") {
			t.Fatal("the remaining budget did not keep the recent user requests")
		}
	})
	t.Run("a heading instead of a tag", func(t *testing.T) {
		core := "# Previous Session Summary:\n## Decisions\n- Retain priority clipping.\n\n## Open Todos\n- Confirm CI checks pass."
		whole := "# User Requests\n1. " + strings.Repeat("background prompt ", 1500) + "\n\n" + core + "\n\n# Artifacts\n- plan.md\n"
		if len(whole) <= handoffSummaryMaxBytes {
			t.Fatalf("test fixture too small: %d bytes", len(whole))
		}
		got := handoffOfLog(t, checkpoint(whole))
		withinBounds(t, got)
		if !strings.HasPrefix(got.Summary, core) {
			t.Fatalf("the previous session's summary is not intact at the start, got prefix %q", got.Summary[:min(120, len(got.Summary))])
		}
	})
	t.Run("a core over the limit", func(t *testing.T) {
		got := handoffOfLog(t, checkpoint("# User Requests\n1. "+strings.Repeat("old prompt ", 300)+"\n\n"+
			"<summary>\n"+strings.Repeat("摘要✅", 3200)+"\n</summary>"))
		withinBounds(t, got)
		if !strings.HasSuffix(got.Summary, "…") {
			t.Fatal("the over-limit <summary> does not say it was cut")
		}
		if !strings.HasPrefix(got.Summary, "<summary>\n摘要") || strings.Contains(got.Summary, "# User Requests") {
			t.Fatal("an over-limit <summary> should take the whole budget")
		}
	})
	t.Run("a large multibyte core", func(t *testing.T) {
		core := "<summary>\n## Decisions\n" + strings.Repeat("€", 5000) +
			"\n## Active Tasks\n- Keep every active task.\n" + strings.Repeat("λ", 1000) +
			"\n## Next Steps\n- UNIQUE_NODE_CORE_TAIL\n</summary>"
		if len(core) < 16<<10 || len(core) > 20<<10 {
			t.Fatalf("core fixture must be 16-20 KiB, got %d bytes", len(core))
		}
		var reqs strings.Builder
		reqs.WriteString("# Resuming from a compaction\n\n# User Requests\n")
		for i := 1; i <= 8; i++ {
			fmt.Fprintf(&reqs, "%d. Request %d %s\n", i, i, strings.Repeat("request context ", 75))
		}
		whole := reqs.String() + "\n" + core + "\n\n# Conversation Logs\n- log.jsonl\n"
		if len(whole) <= handoffSummaryMaxBytes {
			t.Fatalf("checkpoint must exceed %d bytes, got %d", handoffSummaryMaxBytes, len(whole))
		}
		got := handoffOfLog(t, checkpoint(whole))
		withinBounds(t, got)
		if !strings.HasPrefix(got.Summary, core) || !strings.Contains(got.Summary, "UNIQUE_NODE_CORE_TAIL") {
			t.Fatalf("the complete %d-byte core summary was not kept first", len(core))
		}
	})
}

// A checkpoint that quotes text cut before it was summed up is no summary: the recent turns are what is left.
func TestHandoffRejectsACutAgyCheckpoint(t *testing.T) {
	stale := "# Resuming from a compaction\n\n# User Requests\n" +
		"1. <persona-context kind=\"context\" title=\"Continuing conversation\">\n<summary>\nStale summary.\n<truncated 12000 bytes>\n" +
		"2. Follow-up request\n<truncated 45520 bytes>\n"
	got := handoffOfLog(t, strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-11-30T10:00:00Z","content":"Recent question"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T10:00:01Z","content":"Recent answer"}`,
		fmt.Sprintf(`{"step_index":2,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-11-30T10:00:02Z","content":%q}`, stale),
	}, "\n")+"\n",
		proto.Item{Seq: 1, Kind: proto.KindText, Role: "user", Text: "Recent question"},
		proto.Item{Seq: 2, Kind: proto.KindText, Role: "assistant", Text: "Recent answer"},
		proto.Item{Seq: 3, Kind: proto.KindNotice, Role: "system", Text: transcript.CompactedNotice, Compact: &proto.Compact{PreTokens: 2000}})
	want := []node.HandoffTurn{{Role: "user", Text: "Recent question"}, {Role: "assistant", Text: "Recent answer"}}
	if got.Summary != "" || !reflect.DeepEqual(got.Recent, want) {
		t.Fatalf("handoff = %+v, want no summary and recent %+v", got, want)
	}
}

// The plugin runs a compaction in the environment it runs a message in: the assistant's commands, its space and the
// credentials of its skills.
func TestCompactPluginEnvironment(t *testing.T) {
	skills := t.TempDir()
	t.Setenv("PERSONA_SKILLS_DIR", skills)
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	script := filepath.Join(skills, "example", "scripts", "ex.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
		t.Fatal(err)
	}
	fakeexe.WriteMode(t, script, "#!/bin/sh\nprintf 'fake extension command\\n'\n", 0o700)
	if err := os.WriteFile(filepath.Join(skills, "example", "SKILL.md"), []byte("---\nname: example\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n := newCompactsWith(t, map[string]bool{"assistant_environment": true})
	n.prepares(".persona/assistant", []string{})
	n.managed().says(proto.AssistantLark{Gates: []proto.CommandGate{{Command: "ex", Script: "example/scripts/ex.sh", Title: "Example",
		Env: map[string]string{"EXAMPLE_ACCOUNT": "2", "EXAMPLE_TOKEN": "fake-credential-handle=with-equals"}, Secret: []string{"EXAMPLE_TOKEN"}, AllowedEnv: []string{"EXAMPLE_ACCOUNT"}}}})
	n.must("assistant.lark.invalidate", map[string]any{})
	n.tells("First message")
	n.shows(proto.StatusWorking, 2, "")
	n.shows(proto.StatusDone, 3, "")
	read(t, n.ask(compactAssistant, n.id, nil), delivered)
	env := func(params string) map[string]string {
		t.Helper()
		var asked struct {
			Env map[string]string `json:"env"`
		}
		if err := json.Unmarshal([]byte(params), &asked); err != nil {
			t.Fatal(err)
		}
		return asked.Env
	}
	sends := n.agy.asked(send)
	if len(sends) != 2 {
		t.Fatalf("the plugin was asked %d times", len(sends))
	}
	message, compaction := env(sends[0]), env(sends[1])
	if !maps.Equal(message, compaction) {
		t.Fatalf("compacted in %v, the message ran in %v", compaction, message)
	}
	if compaction["PERSONA_ASSISTANT_BIN"] == "" || compaction["PERSONA_SPACE"] != "main" || compaction["EXAMPLE_ACCOUNT"] != "2" ||
		compaction["EXAMPLE_TOKEN"] != "fake-credential-handle=with-equals" {
		t.Fatalf("compacted in %v", compaction)
	}
}
