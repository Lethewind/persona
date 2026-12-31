package sessionops_test

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// contexts is a manager's answers about what a conversation is told, and what it was asked.
type contexts struct {
	*testNode
	reply func(asked contextAsk) map[string]any
	asks  []contextAsk
}

type contextAsk struct {
	SessionID    string `json:"session_id"`
	RecoveryID   string `json:"recovery_id"`
	RecoveryOnly bool   `json:"recovery_only"`
}

const recovered = "RECOVERED RECORDS"

// recovers is a manager that has the records of every compaction.
func recovers(asked contextAsk) map[string]any {
	answer := map[string]any{"text": "- Example snapshot"}
	if asked.RecoveryID != "" {
		answer["recovery_id"], answer["recovery"] = asked.RecoveryID, recovered
	}
	return answer
}

func (n *testNode) contexts(reply func(asked contextAsk) map[string]any) *contexts {
	c := &contexts{testNode: n, reply: reply}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.answers = func(method string, params json.RawMessage) (any, bool) {
		if method != "assistant.context" {
			return nil, false
		}
		var asked contextAsk
		_ = json.Unmarshal(params, &asked)
		n.mu.Lock()
		c.asks = append(c.asks, asked)
		reply := c.reply
		n.mu.Unlock()
		if answer := reply(asked); answer != nil {
			return answer, true
		}
		return errAway, true
	}
	return c
}

func (c *contexts) asked() []contextAsk {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asks)
}

func (c *contexts) replies(reply func(asked contextAsk) map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reply = reply
}

// pending is the number of the compaction whose records the conversation was not told yet.
func (n *testNode) pending(id string) string {
	n.t.Helper()
	got, _ := n.stored(id)["recovery_pending"].(string)
	return got
}

// compacted has the conversation on Claude Code compacted.
func (c *talks) compacted() {
	c.t.Helper()
	run := c.cli.last()
	before := len(run.read(`"/compact`))
	read(c.t, c.ask(compactAssistant, c.id, nil), done)
	c.until("/compact", func() bool { return len(run.read(`"/compact`)) == before+1 })
	run.says(line(`{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"manual"}}`))
	run.says(line(emptyResult))
	c.untilCompacted(c.id, proto.CompactionDone, "")
}

// The message after a compaction takes the records of what was compacted along. A message that fails leaves them for
// the next one, and so does a restart of the node. Once told they are not told again, until the next compaction, which
// has a number of its own.
func TestCompactRecoveryToldOnce(t *testing.T) {
	n := newCompacts(t)
	n.contexts(func(asked contextAsk) map[string]any {
		answer := recovers(asked)
		answer["compact_profile"], answer["compact_instructions"] = compaction.Discussion(), "discussion"
		return answer
	})
	fails := false
	n.answer(func(method string, _ json.RawMessage) (any, error) {
		if fails && method == send {
			return nil, errors.New("rpc failed")
		}
		return map[string]any{"ok": true}, nil
	})
	sent := func(text string) string {
		t.Helper()
		got := n.say(text)
		if (got.result == "") != fails {
			t.Fatalf("%s: %+v", text, got)
		}
		sends := n.agy.asked(send)
		return sends[len(sends)-1]
	}
	compacts := func(rev int64) string {
		t.Helper()
		n.shows(proto.StatusWorking, rev, "")
		n.shows(proto.StatusDone, rev+1, "")
		read(t, n.ask(compactAssistant, n.id, nil), delivered)
		n.shows(proto.StatusWorking, rev+2, "")
		n.shows(proto.StatusDone, rev+3, "")
		n.untilCompaction(proto.CompactionDone, "")
		return n.pending(n.id)
	}
	if strings.Contains(sent("First message"), recovered) {
		t.Fatal("records were told before a compaction")
	}
	first := compacts(2)
	if first == "" {
		t.Fatal("the compaction has no number")
	}
	fails = true
	if !strings.Contains(sent("fails"), recovered) || n.pending(n.id) != first {
		t.Fatalf("a message that failed used the records up: %q, want %q", n.pending(n.id), first)
	}
	before := n.stored(n.id)
	n.agy.conn.Close()
	n.restart(throughTheHub(t))
	kept, _ := n.saved[n.id].(map[string]any)
	for _, field := range []string{"recovery_pending", "recovery_hook_pending", "compact_profile", "compact_instructions", "discussion_ledger"} {
		was, _ := json.Marshal(before[field])
		if is, _ := json.Marshal(kept[field]); string(is) != string(was) {
			t.Errorf("the hub kept %s = %s, want %s", field, is, was)
		}
	}
	n.configure()
	fails = false
	n.connectAgain()
	if got := sent("goes through"); !strings.Contains(got, recovered) || n.pending(n.id) != "" {
		t.Fatalf("after the restart, still to tell %q: %s", n.pending(n.id), got)
	}
	if strings.Contains(sent("the next one"), recovered) {
		t.Fatal("the records were told twice")
	}
	if second := compacts(2); second == "" || second == first {
		t.Fatalf("the next compaction has the number %q, the one before %q", second, first)
	}
}

// What the user's compaction is told to keep is the manager's word: with /compact on Claude Code and Antigravity, in
// the configuration of a Codex thread. Without a word it is the CLI's own compaction.
func TestCompactInstructions(t *testing.T) {
	quietSkills(t)
	const custom = "CUSTOM_COMPACT_RULES: keep open tasks and exact paths."
	for _, instructions := range []string{"", custom} {
		t.Run(map[bool]string{true: "none", false: "custom"}[instructions == ""], func(t *testing.T) {
			told := func(contextAsk) map[string]any {
				return map[string]any{"text": "- Example snapshot", "compact_instructions": instructions}
			}
			want := strings.TrimSpace("/compact " + instructions)

			n := startNode(t, nil)
			n.configure()
			n.contexts(told)
			c := n.talk("claude", startAssistantDir())
			run := c.says("hello", nil)
			c.compacted()
			if got := run.read(`"/compact`); len(got) != 1 || !strings.Contains(got[0], `"content":"`+want+`"`) {
				t.Fatalf("Claude Code was told %s, want %q", got, want)
			}

			agy := newCompacts(t)
			agy.contexts(told)
			agy.tells("First message")
			agy.shows(proto.StatusWorking, 2, "")
			agy.shows(proto.StatusDone, 3, "")
			read(t, agy.ask(compactAssistant, agy.id, nil), delivered)
			var sent struct {
				Text string `json:"text"`
				Only bool   `json:"compact_only"`
			}
			sends := agy.agy.asked(send)
			if _ = json.Unmarshal([]byte(sends[len(sends)-1]), &sent); sent.Text != want || sent.Only != (instructions != "") {
				t.Fatalf("Antigravity was told %+v, want %q", sent, want)
			}

			n = startNode(t, nil)
			n.configure()
			n.contexts(told)
			codex := n.installCodex()
			n.startCodex(codex, nil)
			var thread struct {
				Config map[string]any `json:"config"`
			}
			_ = json.Unmarshal([]byte(codex.got("thread/start")[0]), &thread)
			if got, set := thread.Config["compact_prompt"]; set != (instructions != "") || set && got != custom {
				t.Fatalf("Codex was told %v (%v), want %q", got, set, instructions)
			}
		})
	}
}

// The words the node kept from before are the manager's until it says others. No words is an answer; a manager that says
// nothing of them is an older one.
func TestCompactInstructionsKept(t *testing.T) {
	quietSkills(t)
	for _, c := range []struct {
		name, kept string
		answer     map[string]any
		want, left string
	}{
		{"none now", "STALE_CACHED_4KB", map[string]any{"compact_profile": compaction.Delivery(), "compact_instructions": ""}, "/compact", ""},
		{"nothing said", "KEEP_CACHED", map[string]any{"text": "snapshot"}, "/compact KEEP_CACHED", "KEEP_CACHED"},
		{"an older manager's words", "", map[string]any{"compact_profile": compaction.Delivery(), "compact_instructions": "LEGACY_HUB_TEMPLATE"}, "/compact LEGACY_HUB_TEMPLATE", "LEGACY_HUB_TEMPLATE"},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := rested(t, map[string]any{"launcher": "claude", "compact_instructions": c.kept})
			n.contexts(func(contextAsk) map[string]any { return c.answer })
			n.configure()
			claude := n.installClaude(func(*cliRun, string) {})
			read(t, n.ask(compactAssistant, resting, nil), done)
			if got := n.started(claude).users()[0]; !strings.Contains(got, `"content":"`+c.want+`"`) {
				t.Fatalf("compacted with %s, want %q", got, c.want)
			}
			n.untilStored("the words kept", resting, func(state map[string]any) bool {
				left, _ := state["compact_instructions"].(string)
				return left == c.left
			})
		})
	}
}

// What was asked of the manager before the compaction ended has no records of it: it is asked again, once. An answer
// without records is taken as it is.
func TestCompactRecoveryAskedAgain(t *testing.T) {
	quietSkills(t)
	n := startNode(t, nil)
	n.configure()
	m := n.contexts(recovers)
	c := n.talk("claude", startAssistantDir())
	run := c.says("hello", nil)
	compactsItself := func() {
		t.Helper()
		run.says(line(`{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"auto"}}`))
		n.until("the compaction's number", func() bool { return n.pending(c.id) != "" })
	}
	asked, letGo := make(chan struct{}), make(chan struct{})
	m.replies(func(ask contextAsk) map[string]any {
		if ask.RecoveryID == "" {
			close(asked)
			<-letGo
		}
		return recovers(ask)
	})
	before := len(m.asked())
	sent := make(chan reply, 1)
	go func() { sent <- c.sends("on its way", nil) }()
	<-asked
	compactsItself()
	close(letGo)
	if got := <-sent; got.result == "" {
		t.Fatalf("%+v", got)
	}
	n.until("the message", func() bool { return len(run.read("on its way")) == 1 })
	if got := run.read("on its way")[0]; !strings.Contains(got, recovered) || len(m.asked()) != before+2 {
		t.Fatalf("asked %+v, sent %s", m.asked()[before:], got)
	}
	c.rests()

	m.replies(func(contextAsk) map[string]any { return map[string]any{"text": "snapshot"} })
	compactsItself()
	before = len(m.asked())
	c.says("an empty answer", nil)
	if got := m.asked()[before:]; len(got) != 1 || got[0].RecoveryID == "" {
		t.Fatalf("asked %+v", got)
	}
}

// startHook is the hook Claude Code runs as a session starts again after a compaction.
func startHook(id string, more map[string]any) nodeclient.Request {
	event := map[string]any{"hook_event_name": "SessionStart", "session_id": id, "cwd": startAssistantDir(), "source": "compact"}
	for k, v := range more {
		event[k] = v
	}
	raw, _ := json.Marshal(event)
	return nodeclient.Request{Kind: "hook", Input: raw, Attempt: nodeclient.NewAttempt()}
}

// toldByHook is what the answer to that hook tells the conversation.
func toldByHook(t *testing.T, answer []byte) string {
	t.Helper()
	var got struct {
		Output struct {
			Specific struct {
				Context string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		} `json:"output"`
	}
	if err := json.Unmarshal(answer, &got); err != nil {
		t.Fatal(err)
	}
	return got.Output.Specific.Context
}

// Claude Code's own hook takes the records along at once, whether it runs before the node reads that the compaction is
// over or after. They are not told again with the next message.
func TestCompactRecoveryToldByTheHook(t *testing.T) {
	quietSkills(t)
	for _, first := range []string{"hook", "boundary"} {
		t.Run(first+" first", func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			m := n.contexts(recovers)
			c := n.talk("claude", startAssistantDir())
			run := c.says("hello", nil)
			tells := func() {
				t.Helper()
				before := len(m.asked())
				if got := toldByHook(t, n.dial(startHook(c.id, nil))); got != recovered {
					t.Fatalf("the hook told %q", got)
				}
				if got := m.asked()[before:]; len(got) != 1 || got[0].SessionID != c.id || got[0].RecoveryID == "" || !got[0].RecoveryOnly {
					t.Fatalf("asked %+v", got)
				}
			}
			if first == "hook" {
				read(t, n.ask(compactAssistant, c.id, nil), done)
				n.until("/compact", func() bool { return len(run.read(`"/compact"`)) == 1 })
				tells()
				run.says(line(`{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"manual"}}`))
				run.says(line(emptyResult))
				n.untilCompacted(c.id, proto.CompactionDone, "")
			} else {
				c.compacted()
				tells()
			}
			n.until("nothing left to tell", func() bool {
				waits, _ := n.stored(c.id)["recovery_hook_pending"].(bool)
				return n.pending(c.id) == "" && !waits
			})
			if c.says("the next message", nil); len(run.read(recovered)) != 0 {
				t.Fatal("the records were told twice")
			}
		})
	}
}

// Only the conversation's own start after a compaction is told: no reporting hook, no subagent, no ordinary start asks
// the manager. A manager too slow for the hook leaves the records for the next message.
func TestCompactRecoveryHookLeavesTheRecords(t *testing.T) {
	quietSkills(t)
	n := startNode(t, nil)
	n.configure()
	m := n.contexts(recovers)
	c := n.talk("claude", startAssistantDir())
	run := c.says("hello", nil)
	before := len(m.asked())
	report := startHook(c.id, nil)
	report.ReportOnly = true
	for name, request := range map[string]nodeclient.Request{"a report": report, "a subagent": startHook(c.id, map[string]any{"agent_id": "child"}),
		"an ordinary start": startHook(c.id, map[string]any{"source": "startup"})} {
		if got := toldByHook(t, n.dial(request)); strings.Contains(got, recovered) || len(m.asked()) != before {
			t.Fatalf("%s: told %q, asked %+v", name, got, m.asked()[before:])
		}
	}
	letGo := make(chan struct{})
	m.replies(func(ask contextAsk) map[string]any { <-letGo; return recovers(ask) })
	if got := toldByHook(t, n.dial(startHook(c.id, nil))); got != "" {
		t.Fatalf("told %q without an answer", got)
	}
	close(letGo)
	number := n.pending(c.id)
	if number == "" {
		t.Fatal("the records were used up")
	}
	c.compacted()
	if waits, _ := n.stored(c.id)["recovery_hook_pending"].(bool); waits || n.pending(c.id) != number {
		t.Fatalf("after the boundary %q is to be told, want %q", n.pending(c.id), number)
	}
	if c.says("the next message", nil); len(run.read(recovered)) != 1 {
		t.Fatal("the next message did not take the records along")
	}
}

// preCompact is the hook Claude Code runs before it compacts, from the process of the conversation or not.
func preCompact(id string) nodeclient.Request {
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "PreCompact", "session_id": id, "cwd": startAssistantDir()})
	return nodeclient.Request{Kind: "hook", Input: raw, Attempt: nodeclient.NewAttempt()}
}

// A discussion keeps what was asked and what was found through its compactions: the hook adds it to what Claude Code is
// told to keep, and the next compaction adds to it. Only the conversation's own process is given it, and only for a
// discussion, with or without words of the manager's.
func TestCompactDiscussion(t *testing.T) {
	quietSkills(t)
	for _, words := range []string{"discussion", ""} {
		t.Run("words="+words, func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			dir, home := startAssistantDir(), os.Getenv("HOME")
			profile := compaction.Discussion()
			n.contexts(func(asked contextAsk) map[string]any {
				answer := recovers(asked)
				answer["compact_profile"], answer["compact_instructions"] = profile, words
				return answer
			})
			c := n.talk("claude", dir)
			c.says("hello", nil)
			run := c.says("the manager says what the conversation is", nil)
			keeps := func(id string, request func(nodeclient.Request) []byte) string {
				t.Helper()
				var got struct {
					Output any `json:"output"`
				}
				if err := json.Unmarshal(request(preCompact(id)), &got); err != nil {
					t.Fatal(err)
				}
				text, _ := got.Output.(string)
				return text
			}
			own := func(request nodeclient.Request) []byte { return run.asks(n, request) }
			asks := func(text string) string {
				return `{"type":"user","sessionId":"` + c.id + `","message":{"role":"user","content":"` + text + `"}}`
			}
			writeClaudeTranscript(t, home, dir, c.id, asks("Check guide.md:42?"))
			if got := keeps(c.id, n.dial); got != "" || compaction.Load(n.data(), c.id) != "" {
				t.Fatalf("another process was given %q", got)
			}
			if got := keeps(c.id, own); !strings.Contains(got, "guide.md:42") || !strings.Contains(compaction.Load(n.data(), c.id), "guide.md:42") {
				t.Fatalf("the hook gave %q", got)
			}
			if ledger, _ := n.stored(c.id)["discussion_ledger"].(string); !strings.Contains(ledger, "guide.md:42") {
				t.Fatalf("the manager keeps %q", ledger)
			}
			appendClaudeTranscript(t, home, dir, c.id, asks("Correction: check next.md:10"))
			if got := keeps(c.id, own); !strings.Contains(got, "guide.md:42") || !strings.Contains(got, "next.md:10") {
				t.Fatalf("the next one gave %q", got)
			}
			profile = compaction.Delivery()
			c.says("a delivery now", nil)
			if got := keeps(c.id, own); got != "" {
				t.Fatalf("a delivery was given %q", got)
			}
		})
	}
}

// A message that is to carry nothing of the owner's, as a public one, does not take the records along, and the node does
// not ask for them. They wait for the next message that may.
func TestCompactRecoveryNotForAPublicMessage(t *testing.T) {
	quietSkills(t)
	n := startNode(t, nil)
	n.configure()
	m := n.contexts(recovers)
	c := n.talk("claude", startAssistantDir())
	run := c.says("hello", nil)
	c.compacted()
	number, before := n.pending(c.id), len(m.asked())
	if number == "" {
		t.Fatal("the compaction has no number")
	}
	if c.says("a public one", map[string]any{"public": true}); len(c.cli.last().read(recovered)) != 0 || len(m.asked()) != before {
		t.Fatalf("asked %+v for a public message", m.asked()[before:])
	}
	if n.pending(c.id) != number {
		t.Fatalf("still to tell %q, want %q", n.pending(c.id), number)
	}
	if c.says("the owner's", nil); len(c.cli.last().read(recovered)) != 1 {
		t.Fatalf("the owner's message did not take the records along; the same process %v", c.cli.last() == run)
	}
}
