//go:build !node_shard || node_assistant

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const snapA = `**这是主对话**：示例用户平时都在这里找你，接着之前聊过的事往下做。

- 现在：2026-11-01 周日 15:04（Asia/Shanghai）
- 在线的电脑：服务器（server）
- Agents：需要你 1 个，完成未看 0 个，工作中 0 个（详情用 agents_list）
  - 需要你：修登录（server，session_id=aaaaaaaa）
- 飞书日历今天接下来：16:00–17:00 评审
- 已安排的跟进：没有`

// A long conversation about to be let go is compacted first; a compaction makes the next message carry the whole
// snapshot again.
func TestAssistantIdleCompaction(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	recordtest.Put(n.state, id, recordtest.Row{IsMain: true})
	in := &stdinBuf{}
	p := testProc(agentexec.ProcessStart{ID: id, Agent: "claude", Stdin: in})
	n.processes.Register(id, "", p)
	stream := func(lines ...string) { n.readAssistant(p, strings.NewReader(strings.Join(lines, "\n")+"\n")) }
	_, commit := n.turnContext(id, contextAnswer{Text: snapA})
	commit()

	stream(`{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":2,"cache_read_input_tokens":180000,"cache_creation_input_tokens":900}}},"parent_tool_use_id":null}`,
		`{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":2,"cache_read_input_tokens":9000}}},"parent_tool_use_id":"toolu_1"}`,
		`{"type":"result","subtype":"success"}`)
	later := time.Now().Add(nodeassistant.IdleTimeout + time.Minute)
	tokens, reap, compact := nowOf(p).Context, p.Reapable(later), p.IdleCompactable()
	if tokens != 180902 {
		t.Fatalf("context %d: the main thread's last request, not a subagent's", tokens)
	}
	if !reap || !compact {
		t.Fatalf("idle and long: reapable %v, compact first %v", reap, compact)
	}

	n.compactIdle(p)
	var sent any
	if err := json.Unmarshal([]byte(in.String()), &sent); err != nil || !reflect.DeepEqual(sent, map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": "/compact"}}) {
		t.Fatalf("sent %s: %v", in.String(), err)
	}
	reap, stuck := p.Reapable(time.Now().Add(5*time.Minute)), p.Reapable(time.Now().Add(11*time.Minute))
	if reap || !stuck {
		t.Fatalf("while compacting: let go %v; one that never reports back let go after 10 minutes %v", reap, stuck)
	}
	stream(`{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"manual","pre_tokens":180902,"post_tokens":9500}}`,
		`{"type":"result","subtype":"success"}`)
	tokens, busy := nowOf(p).Context, p.Turning()
	reap, compact = p.Reapable(time.Now().Add(nodeassistant.IdleTimeout+time.Minute)), p.IdleCompactable()
	if tokens != 9500 || busy {
		t.Fatalf("after the compaction: context %d, busy %v", tokens, busy)
	}
	if !reap || compact {
		t.Fatalf("compacted: let go next time (reapable %v), not compacted again (%v)", reap, compact)
	}
	if block, _ := n.turnContext(id, contextAnswer{Text: snapA}); !strings.Contains(block, "实时快照（") {
		t.Fatalf("after a compaction the whole snapshot again:\n%s", block)
	}
}

// A process that starts with other tools than the conversation's last one says so: that start writes the whole
// history again.
func TestToolsChangedIsLogged(t *testing.T) {
	n := assistantNode(t)
	var logs bytes.Buffer
	n.logger = log.New(&logs, "", 0)
	const id = "11111111-2222-3333-4444-555555555555"
	p := testProc(agentexec.ProcessStart{ID: id, Agent: "claude"})
	start := func(tools string) {
		n.readAssistant(p, strings.NewReader(`{"type":"system","subtype":"init","tools":[`+tools+`]}`+"\n"))
	}
	start(`"Read","mcp__persona__agents_list","mcp__persona__phone_device_info"`)
	start(`"mcp__persona__phone_device_info","Read","mcp__persona__agents_list"`)
	if logs.Len() != 0 {
		t.Fatalf("the same tools in another order: %s", logs.String())
	}
	start(`"Read","mcp__persona__agents_list"`)
	if !strings.Contains(logs.String(), "mcp__persona__phone_device_info") { // the tool that went, in whatever words
		t.Fatalf("logged %q", logs.String())
	}
}

// assistant.context carries the conversation's launch directory so the hub can resolve a new space conversation's
// context on its first turn, before assistant.send returns or sessions.changed arrives (#17557).
func TestAssistantContextSendsCwd(t *testing.T) {
	n := codexTestNode(t)
	ctx := t.Context()
	var mu sync.Mutex
	var calls []map[string]any
	peer, closePeer := fakeRuntimePeer(t, func(method string, raw json.RawMessage) (any, error) {
		if method == "assistant.context" {
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			mu.Lock()
			calls = append(calls, body)
			mu.Unlock()
			return map[string]any{"text": "- 现在：测试时间"}, nil
		}
		return map[string]any{}, nil
	})
	n.peer = peer
	t.Cleanup(closePeer)

	// Existing session state supplies cwd to assistantContext(id).
	const spaceDir = "/home/u/.persona/tracks/qa-plain"
	recordtest.Put(n.state, "sess-known", recordtest.Row{Launcher: "claude", Cwd: spaceDir})
	_ = n.assistantContext("sess-known")

	// A new session has no id yet. Only the source kind travels with the query.
	sources := []proto.MessageSource{
		{Kind: proto.SourceNotice}, {Kind: proto.SourceSupervision},
		{Kind: proto.SourceConversation, OwnerQuoted: true},
		{Kind: proto.SourceExtension, Origin: proto.MessageOriginChannelHuman, Title: "Feishu"},
	}
	for i := range sources {
		n.assistantContextForCwd(sessionassistant.WithSource(ctx, &sources[i]), "", spaceDir, "hello codex", "")
	}

	// Real admitAssistant supplies cwd on assistant.context during a send even when session state has none.
	viewErrorsClaude(t, n, &stdinBuf{}, func(s *procNow) { s.Cwd = spaceDir })
	recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "claude", StartedAt: time.Now().UTC()})
	if _, err := n.admitAssistant(sessionassistant.WithInterject(ctx, true), assistantMessage{id: testThread, cwd: spaceDir, launcher: "claude", text: "hello space"}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) < len(sources)+2 {
		t.Fatalf("missing context calls: %v", calls)
	}
	for i, call := range calls[:len(sources)+2] {
		var kind any
		if i > 0 && i <= len(sources) {
			kind = sources[i-1].Kind
		}
		if call["cwd"] != spaceDir || call["message_source_kind"] != kind || i > 0 && call["query"] == nil {
			t.Fatalf("context %d: want cwd %q and kind %v, got %v", i, spaceDir, kind, call)
		}
	}
}

var snapNow = time.Date(2026, 11, 1, 14, 0, 0, 0, time.UTC)

// notifiedLine is the hub's recently notified line for list, as the production template renders it.
func notifiedLine(list ...prompts.SnapshotNotified) string {
	text := prompts.RenderSnapshot(prompts.Snapshot{Now: snapNow, Zone: "UTC", Notified: list, NotifiedTotal: len(list)})
	for l := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(l, "- 最近通知过用户的") {
			return l
		}
	}
	return ""
}

func supervisionQuestion(task, card string, decisions ...prompts.TodoDecision) string {
	return prompts.RelayMessageText(prompts.RenderSupervise(prompts.Supervise{
		Asked: true,
		Entries: []prompts.SuperviseEntry{{
			ID: task, Title: "Review", Kind: "ask",
			Asks: []prompts.SuperviseAsk{{ID: card, Text: "Check " + card}},
			Decisions: prompts.RenderTodoDecisions(prompts.TodoDecisions{
				Language: "English", Title: "Review", Decisions: decisions,
			}),
		}},
	}), &proto.MessageSource{Kind: proto.SourceSupervision}, card)
}

func TestSupervisionDecisionDelivery(t *testing.T) {
	n := codexTestNode(t)
	withFakeHub(t, n)
	in := &fakeClaudeIn{}
	p := viewErrorsClaude(t, n, in)
	in.p = p
	ctx := sessionassistant.WithSource(t.Context(), &proto.MessageSource{Kind: proto.SourceSupervision})
	send := func(card string, decisions ...prompts.TodoDecision) string {
		t.Helper()
		text := supervisionQuestion("task-1", card, decisions...)
		if _, err := n.admitAssistant(ctx, assistantMessage{id: testThread, cwd: p.StartedWith().Cwd, launcher: "claude", text: text}); err != nil {
			t.Fatal(err)
		}
		lines := in.userLines()
		line := lines[len(lines)-1]
		p.CommandLifecycle(line.id, "queued")
		p.CommandLifecycle(line.id, "started")
		got := line.text
		if !strings.Contains(got, "interaction_id="+card) || !strings.Contains(got, "Check "+card) || prompts.RelayMessageID(got) != card {
			t.Fatalf("lost current request or relay identity: %s", got)
		}
		n.readAssistant(p, strings.NewReader(`{"type":"result","subtype":"success"}`+"\n"))
		return got
	}
	first := prompts.TodoDecision{N: 1, Question: "Which branch?", Choice: "keep-stable"}
	second := prompts.TodoDecision{N: 2, Question: "Release?", Choice: "wait-for-review"}
	if got := send("card-1", first); !strings.Contains(got, first.Choice) {
		t.Fatalf("missing initial decision: %s", got)
	}
	if got := send("card-2", first, second); strings.Contains(got, first.Choice) || !strings.Contains(got, second.Choice) {
		t.Fatalf("expected only the appended decision: %s", got)
	}
	if got := send("card-3", first, second); strings.Contains(got, first.Choice) || strings.Contains(got, second.Choice) {
		t.Fatalf("replayed unchanged decisions: %s", got)
	}
	n.contextCompacted(testThread)
	if got := send("card-4", first, second); !strings.Contains(got, first.Choice) || !strings.Contains(got, second.Choice) {
		t.Fatalf("missing decisions after compaction: %s", got)
	}
}

// Exercise invalidation through real node lifecycle events.
func TestSupervisionDecisionNeedsSuccessfulTurn(t *testing.T) {
	row := prompts.TodoDecision{N: 1, Question: "Release?", Choice: "Wait"}
	text := supervisionQuestion("task", "card", row)
	for _, test := range []string{"failed turn", "queued", "compaction during write", "replacement process", "ordinary input"} {
		t.Run(test, func(t *testing.T) {
			n := codexTestNode(t)
			p := viewErrorsClaude(t, n, &stdinBuf{})
			_, commit := p.SupervisionInput(text, true, func() {})
			success := func() {
				n.readAssistant(p, strings.NewReader(`{"type":"result","subtype":"success"}`+"\n"))
			}
			supervised := true
			switch test {
			case "failed turn":
				commit()
				n.readAssistant(p, strings.NewReader(`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"request failed"}`+"\n"))
			case "queued":
				id := holdsInput(t, p, true, agentexec.ProcessInput{Supervision: true})
				commit()
				p.CommandLifecycle(id, "cancelled")
				success()
			case "compaction during write":
				n.contextCompacted(testThread)
				commit()
				success()
			case "replacement process":
				commit()
				success()
				p = testProc(agentexec.ProcessStart{ID: testThread})
			case "ordinary input":
				commit()
				success()
				supervised = false
			}
			if got, _ := p.SupervisionInput(text, supervised, func() {}); got != text {
				t.Fatalf("reused an unconfirmed decision or changed ordinary input: %s", got)
			}
		})
	}
}

func TestSupervisionDecisionCodexReceipts(t *testing.T) {
	n := codexTestNode(t)
	p, c, _ := newFakeCodex(t, n, t.TempDir(), func(s *procNow) { s.ID = testThread })
	n.processes.Register(testThread, "", p)
	row := prompts.TodoDecision{N: 1, Question: "Which release?", Choice: "stable"}
	text := supervisionQuestion("task", "card", row)
	_, commit := p.SupervisionInput(text, true, func() {})
	// A fast result can beat the writer's receipt.
	n.codexNotified(c, "turn/completed", json.RawMessage(`{"turn":{"id":"first","status":"completed"}}`))
	commit()
	got, commit := p.SupervisionInput(text, true, func() {})
	if strings.Contains(got, row.Choice) {
		t.Fatalf("lost confirmed prefix: %s", got)
	}
	commit()
	n.codexNotified(c, "turn/completed", json.RawMessage(`{"turn":{"id":"second","status":"interrupted"}}`))
	if got, _ := p.SupervisionInput(text, true, func() {}); got != text {
		t.Fatalf("reused history after interruption: %s", got)
	}
}

func fakeRuntimePeer(t *testing.T, onCall func(method string, params json.RawMessage) (any, error)) (*rpc.Peer, func()) {
	t.Helper()
	aR, bW := io.Pipe()
	bR, aW := io.Pipe()
	client := rpc.New("node", aW)
	server := rpc.New("runtime", bW)
	server.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		return onCall(method, params)
	}
	go func() { _ = client.Serve(context.Background(), aR) }()
	go func() { _ = server.Serve(context.Background(), bR) }()
	return client, func() {
		_ = aW.Close()
		_ = bW.Close()
		_ = aR.Close()
		_ = bR.Close()
	}
}
