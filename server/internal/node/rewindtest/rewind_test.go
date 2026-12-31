//go:build !windows

package rewindtest_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// sourced is a conversation of four turns: the owner's, a task supervision message's, another conversation's and a schedule's.
func sourced() []any {
	var out []any
	parent := ""
	for _, turn := range [][2]string{
		{"own", "an owner's question"},
		{"sup", prompts.RenderSupervise(prompts.Supervise{Level: "info", Leader: true, Entries: []prompts.SuperviseEntry{{ID: "t1", Title: "Check", Kind: "idle"}}})},
		{"rel", prompts.RenderRelay(prompts.Relay{FromID: "conv-2", FromTitle: "Other", Tool: "conversation_send", Hop: 1, MaxHops: 3, Text: "please look"})},
		{"sch", prompts.RenderTaskRun(prompts.TaskRun{Label: "Daily check", Prompt: "look at the news"})},
	} {
		id := turn[0]
		out = append(out, line("user", id, parent, turn[1]), line("assistant", id+"A", id, "ok"),
			map[string]any{"type": "system", "subtype": "turn_duration", "uuid": id + "T", "parentUuid": id + "A", "version": claudeVersion})
		parent = id + "T"
	}
	return out
}

// A turn a supervision message, another conversation or a schedule started is gone back over like one's own: the next message
// resumes before it, also when the node restarted in between, and the turn stays out after that message and another restart.
func TestRewindToATurnNobodyTyped(t *testing.T) {
	for _, tc := range []struct {
		target, anchor string
		left           []string
	}{
		{"sup", "ownA", []string{"own", "ownA"}},
		{"rel", "supA", []string{"own", "ownA", "sup", "supA"}},
		{"sch", "relA", []string{"own", "ownA", "sup", "supA", "rel", "relA"}},
		{"schA", "sch", []string{"own", "ownA", "sup", "supA", "rel", "relA", "sch"}},
	} {
		t.Run(tc.target, func(t *testing.T) {
			c := newComputer(t, sourced())
			res, err := c.rewind(tc.target, false, "")
			if err != nil || res.Prompt != "" || res.Anchor != tc.anchor {
				t.Fatalf("answer %+v, %v", res, err)
			}
			c.shows("rewound", tc.left...)
			c.restart()
			c.shows("after a restart", tc.left...)
			c.send("go on")
			c.until("the next message", func() bool { return len(c.taken()) == 1 && len(c.lines()) == len(tc.left)+2 })
			if starts := c.starts(); argAfter(starts[len(starts)-1], "--resume-session-at") != tc.anchor {
				t.Fatalf("started with %v, want it to resume at %s", starts[len(starts)-1], tc.anchor)
			}
			all := c.lines()
			if !slices.Equal(all[:len(tc.left)], tc.left) {
				t.Fatalf("after the next message %v, want %v first", all, tc.left)
			}
			c.restart()
			c.shows("after the next message and a restart", all...)
		})
	}
}

// refused is a clean turn, one with a tool step, and a refused one, as Claude Code wrote them
// (transcript/testdata/rewind/refusal.jsonl), without the turn after it. onlyTurn: the refused one alone.
func refused(t *testing.T, onlyTurn bool) []any {
	t.Helper()
	var out []any
	for _, l := range readLines[json.RawMessage](t, filepath.Join("..", "..", "transcript", "testdata", "rewind", "refusal.jsonl")) {
		s := string(l)
		if strings.Contains(s, `"uuid":"9ebffdf9`) {
			break
		}
		if onlyTurn && len(out) == 0 {
			if !strings.Contains(s, `"uuid":"f40aec32`) {
				continue
			}
			s = strings.Replace(s, `"parentUuid":"264919d6-0c56-4ac1-b689-b290f5db1b45"`, `"parentUuid":null`, 1)
		}
		out = append(out, json.RawMessage(s))
	}
	return out
}

const (
	refusedMessage = "f40aec32-13b4-43aa-a8ec-62cb80f08334"
	refusal        = "36db6527-21f3-4bcf-8e0b-54f667ac4d74"
	beforeRefused  = "264919d6-0c56-4ac1-b689-b290f5db1b45"
)

// A refused turn leaves what was refused in the context, so every later turn is refused too. Rewinding works on that state: from
// the refusal itself or further back, and the next message resumes without the refused one.
func TestRewindOutOfARefusedTurn(t *testing.T) {
	for _, tc := range []struct{ name, target, anchor string }{
		{"the refused message", refusedMessage, beforeRefused},
		{"the refusal", refusal, beforeRefused},
		{"further back, where the cause was", beforeRefused, "6062411d"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newComputer(t, refused(t, false))
			if _, err := c.rewind(tc.target, false, ""); err != nil {
				t.Fatal(err)
			}
			c.restart()
			c.send("go on without it")
			c.until("the next message", func() bool { return len(c.taken()) == 1 })
			starts := c.starts()
			if got := argAfter(starts[len(starts)-1], "--resume-session-at"); got == "" || !strings.HasPrefix(got, tc.anchor) {
				t.Fatalf("resumed at %q, want %s", got, tc.anchor)
			}
			if strings.Contains(c.taken()[0], "POISON") {
				t.Fatal("the refused words were sent again")
			}
			if slices.Contains(c.lines(), refusedMessage) {
				t.Fatal("the refused message is still shown")
			}
			// the pruning of refused turns must not cut the file under the rewind point
			if raw, err := os.ReadFile(transcriptPath(c.home)); err != nil || !strings.Contains(string(raw), refusedMessage) {
				t.Fatalf("the transcript was cut: %v", err)
			}
		})
	}
}

// A refusal with words is written under the model's name, not as an API error: going back from it leaves out the refused message
// too, before and after the node restarts.
func TestRewindOutOfATurnRefusedWithWords(t *testing.T) {
	const message, answer = "43002598-4c39-47b3-a542-e0a63ee2b051", "87c3e0f4-e374-4e1d-82a5-38a1fb2c37fa"
	c := newComputer(t, readLines[any](t, filepath.Join("..", "..", "transcript", "testdata", "rewind", "refusal-text.jsonl")))
	refusal := c.lines()[3]
	p := c.preview(refusal)
	if !p.Moved || string(p.TargetItemID) != message+"#0" {
		t.Fatalf("preview of %s: %+v", refusal, p)
	}
	if res, err := c.rewind(refusal, false, p.Boundary); err != nil || !strings.HasPrefix(res.Anchor, answer) {
		t.Fatalf("answer %+v, %v", res, err)
	}
	c.restart()
	c.send("go on without it")
	c.until("the next message", func() bool { return len(c.taken()) == 1 })
	if starts := c.starts(); argAfter(starts[len(starts)-1], "--resume-session-at") != answer {
		t.Fatalf("starts %v", starts)
	}
	if slices.Contains(c.lines(), message) {
		t.Fatal("the refused message is still shown")
	}
}

// The first message of a conversation refused: going back before it starts the conversation afresh.
func TestRewindOutOfARefusedFirstTurn(t *testing.T) {
	c := newComputer(t, refused(t, true))
	res, err := c.rewind(refusal, false, "")
	if err != nil || !res.FirstMessage {
		t.Fatalf("answer %+v, %v", res, err)
	}
	c.send("something else")
	c.until("the next message", func() bool { return len(c.taken()) == 1 })
	starts := c.starts()
	if last := starts[len(starts)-1]; slices.Contains(last, "--resume") || argAfter(last, "--session-id") != conversation {
		t.Fatalf("started with %v", last)
	}
}

// running is sourced's conversation with a turn that does not end, and messages that wait behind it.
func running(t *testing.T, waiting ...string) *computer {
	t.Helper()
	return runningOn(newComputer(t, sourced()), waiting...)
}

func runningOn(c *computer, waiting ...string) *computer {
	c.t.Helper()
	c.put("hold", "")
	c.send("the running question")
	c.until("the running turn", func() bool { return len(c.taken()) == 1 })
	for _, text := range waiting {
		c.send(text)
	}
	c.until("the messages to wait", func() bool { return c.preview("sch").Waiting == len(waiting) })
	return c
}

// last is what the hub was told last.
func (c *computer) last() (st storedRewind) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.puts) > 0 {
		st = c.puts[len(c.puts)-1]
	}
	return st
}

// got waits for the model to have as many messages as want has, and checks each holds its words.
func (c *computer) got(want ...string) {
	c.t.Helper()
	c.until("the messages to go in", func() bool { return len(c.taken()) >= len(want) })
	taken := c.taken()
	if len(taken) != len(want) {
		c.t.Fatalf("the model got %v, want %v", taken, want)
	}
	for i, w := range want {
		if !strings.Contains(taken[i], w) {
			c.t.Fatalf("the model got %v, want %v", taken, want)
		}
	}
}

// A rewind that asks for it stops the running turn. The messages that had not started are kept through it and go in after, once
// and in order, the first one resuming at the rewind point; the one Claude Code had taken in is not sent again.
func TestStopAndRewindKeepsWaitingMessages(t *testing.T) {
	c := running(t, "a waiting message", "the owner's next question")
	p := c.preview("sch")
	if !p.Working || p.Turns != 2 {
		t.Fatalf("preview %+v", p)
	}
	if _, err := c.rewind("sch", false, p.Boundary); codeOf(err) != "rewind_busy" {
		t.Fatalf("a client that does not ask to stop: %v", err)
	}
	if res, err := c.rewind("sch", true, p.Boundary); err != nil || res.Anchor != "relA" {
		t.Fatalf("answer %+v, %v", res, err)
	}
	c.got("the running question", "a waiting message", "the owner's next question")
	if starts := c.starts(); len(starts) != 2 || argAfter(starts[1], "--resume-session-at") != "relA" {
		t.Fatalf("starts %v", starts)
	}
	raw, err := os.ReadFile(transcriptPath(c.home))
	if err != nil || strings.Count(string(raw), "a waiting message") != 1 || strings.Count(string(raw), "the running question") != 1 {
		t.Fatalf("a message went in twice: %v\n%s", err, raw)
	}
}

// A message that waited when the owner confirmed and started before Claude Code got its cancel is cut with the turn, so it goes in
// again. So does one Claude Code had not said anything of yet, when it answers no cancel.
func TestStopAndRewindSendsAgainWhatCouldNotBeCancelled(t *testing.T) {
	for _, tc := range []struct{ name, knob, value string }{
		{"it had just started", "late", "waiting"},
		{"it was not acknowledged", "deaf", "yes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := running(t)
			c.put(tc.knob, tc.value)
			c.send("a waiting message")
			c.until("the message to wait", func() bool { return c.preview("sch").Waiting == 1 })
			if _, err := c.rewind("sch", true, c.preview("sch").Boundary); err != nil {
				t.Fatal(err)
			}
			c.got("the running question", "a waiting message")
			if starts := c.starts(); argAfter(starts[len(starts)-1], "--resume-session-at") != "relA" {
				t.Fatalf("starts %v", starts)
			}
			c.until("its answer", func() bool { return len(c.lines()) == 8 })
		})
	}
}

// A turn that arrived after the preview the owner confirmed is not rewound over: nothing changes and the client is told to look again.
func TestRewindRefusesWhatArrivedSinceThePreview(t *testing.T) {
	c := newComputer(t, sourced())
	confirmed := c.preview("sup")
	c.send("a new message")
	c.until("its answer", func() bool { return len(c.lines()) == 10 })
	c.until("its turn to end", func() bool { return !c.preview("sup").Working }) // a little after its answer is written
	all := c.lines()
	for _, stop := range []bool{false, true} {
		if _, err := c.rewind("sup", stop, confirmed.Boundary); codeOf(err) != "rewind_mismatch" {
			t.Fatalf("stop %v: %v", stop, err)
		}
		c.shows("refused", all...)
	}
	again := c.preview("sup")
	if again.Turns != confirmed.Turns+1 {
		t.Fatalf("preview %+v after %+v", again, confirmed)
	}
	c.until("the conversation to settle", func() bool { _, err := c.rewind("sup", false, again.Boundary); return err == nil })
	c.shows("rewound", "own", "ownA")
}

// One that starts while the running turn is stopped is not rewound over either, and the messages taken back by then still go in.
func TestStopAndRewindRefusesWhatStartedMeanwhile(t *testing.T) {
	c := running(t, "a waiting message")
	c.put("late", "other")
	if _, err := c.rewind("sch", true, c.preview("sch").Boundary); codeOf(err) != "rewind_mismatch" {
		t.Fatalf("answer %v", err)
	}
	c.got("the running question", "a waiting message")
	if starts := c.starts(); argAfter(starts[len(starts)-1], "--resume-session-at") != "" {
		t.Fatalf("it went on from a rewind: %v", starts)
	}
	if lines := c.lines(); !slices.Contains(lines, "sch") || !slices.Contains(lines, "auto") {
		t.Fatalf("shows %v", lines)
	}
}

// The messages taken back go in ahead of a newer one, also when the node died before they did.
func TestHeldMessagesGoInFirst(t *testing.T) {
	c := running(t, "the first one", "the second one")
	release := c.hold()
	defer release()
	if _, err := c.rewind("sch", true, ""); err != nil {
		t.Fatal(err)
	}
	stored := func() string { c.mu.Lock(); defer c.mu.Unlock(); return string(c.stored[conversation]) }
	c.until("the hub to have them", func() bool { return strings.Contains(stored(), "the second one") })
	died, transcript := stored(), readLines[any](t, transcriptPath(c.home))

	sent := make(chan error, 1)
	go func() { sent <- c.try("assistant.send", newer, nil) }()
	c.stays("the newer one behind them", func() bool { return len(c.taken()) == 1 })
	release()
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	c.got("the running question", "the first one", "the second one", "a newer one")
	c.stop()

	next := newComputer(t, transcript) // what the node that died before sending them left
	next.stop()
	next.stored[conversation] = json.RawMessage(strings.ReplaceAll(died, c.home, next.home))
	next.start()
	next.call("assistant.send", newer, nil)
	next.got("the first one", "the second one", "a newer one")
	if starts := next.starts(); argAfter(starts[0], "--resume-session-at") != "relA" {
		t.Fatalf("starts %v", starts)
	}
}

// The messages go in on the connection that is there: one that ended starts nothing and sends nothing more, and the next one sends
// each of them once. It ends while the hub is asked what to run, or while Claude Code starts with the first one.
func TestHeldMessagesFollowTheConnection(t *testing.T) {
	for _, starting := range []bool{false, true} {
		t.Run(fmt.Sprintf("starting %v", starting), func(t *testing.T) {
			c := running(t, "the first one", "the second one")
			release, runs := func() {}, 1
			if starting {
				c.put("slow", "")
				runs = 2
			} else {
				release = c.hold()
			}
			defer release()
			if _, err := c.rewind("sch", true, c.preview("sch").Boundary); err != nil {
				t.Fatal(err)
			}
			c.until("the hub to have them", func() bool { st := c.last(); return len(st.Held) == 2 && st.Anchor == "relA" })
			c.until("the start", func() bool { return len(c.starts()) == runs })
			c.stop()
			release()
			_ = os.Remove(filepath.Join(c.home, "slow"))
			c.stays("nothing sent without a connection", func() bool { return len(c.taken()) == 1 && len(c.starts()) == runs })
			c.start()
			c.got("the running question", "the first one", "the second one")
			c.until("none to be held", func() bool { return len(c.last().Held) == 0 })
			if starts := c.starts(); len(starts) != runs+1 || argAfter(starts[runs], "--resume-session-at") != "relA" {
				t.Fatalf("starts %v", starts)
			}
		})
	}
}

// The rewind is settled and its first message forgotten in one write: a node that dies after any of them sends none twice.
func TestAHeldMessageAndItsRewindSettleInOneWrite(t *testing.T) {
	c := running(t, "the first one", "the second one")
	if _, err := c.rewind("sch", true, c.preview("sch").Boundary); err != nil {
		t.Fatal(err)
	}
	c.got("the running question", "the first one", "the second one")
	c.until("none to be held", func() bool { return len(c.last().Held) == 0 })
	c.mu.Lock()
	defer c.mu.Unlock()
	cut := false
	for i, st := range c.puts {
		cut = cut || st.Anchor != ""
		if first := len(st.Held) > 0 && st.Held[0].Text == "the first one"; cut && first != (st.Anchor != "") {
			t.Fatalf("write %d: rewind to go on from %q, held %v", i, st.Anchor, st.Held)
		}
	}
	if !cut {
		t.Fatal("no write told of the rewind")
	}
}

// A message that names a file goes in again with it. When the file is gone meanwhile, the conversation will never take it: the
// manager gets it to show the owner, as soon as it takes it, and the ones behind it go in, in their order and ahead of a newer one.
func TestAHeldMessageRefusedForGoodIsKeptForTheOwner(t *testing.T) {
	for _, gone := range []bool{false, true} {
		t.Run(fmt.Sprintf("file gone %v", gone), func(t *testing.T) {
			c := running(t)
			notes := c.sendNamingFile()
			c.send("the second one")
			c.until("the messages to wait", func() bool { return c.preview("sch").Waiting == 2 })
			if gone {
				if err := os.Remove(notes); err != nil {
					t.Fatal(err)
				}
				c.mu.Lock()
				c.deaf = true
				c.mu.Unlock()
			}
			if _, err := c.rewind("sch", true, c.preview("sch").Boundary); err != nil {
				t.Fatal(err)
			}
			if !gone {
				c.got("the running question", "read the notes", "the second one")
				if n := strings.Count(c.taken()[1], notes); n != 1 {
					t.Fatalf("it names the file %d times: %s", n, c.taken()[1])
				}
				return
			}
			c.call("assistant.send", newer, nil) // the refused one holds up nothing, and is kept until the manager has it
			c.got("the running question", "the second one", "a newer one")
			if held := c.last().Held; len(held) != 1 || !strings.Contains(held[0].Text, "read the notes") {
				t.Fatalf("held %+v", held)
			}
			c.set(func() { c.deaf = false })
			c.until("none to be held", func() bool { return len(c.last().Held) == 0 })
			c.mu.Lock()
			defer c.mu.Unlock()
			if len(c.kept) != 1 || c.kept[0].SessionID != conversation || c.kept[0].Message.ClientMsgID != "msg-1" ||
				!strings.Contains(c.kept[0].Message.Text, "read the notes") || c.kept[0].Reason == "" {
				t.Fatalf("the manager was given %+v", c.kept)
			}
		})
	}
}

// So does one that picks a skill, which the node finds only for the owner of the manager that sent the message.
func TestAHeldMessageKeepsItsSkill(t *testing.T) {
	c := running(t)
	dir := filepath.Join(identity.AssistantDir(c.home), ".claude", "skills", "tidy")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: tidy\ndescription: tidies up\n---\nTidy up.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Skills []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"skills"`
	}
	c.call("skills.list", map[string]any{"catalog": true, "skill_owner": "someone", "machine_id": "test-box", "session_id": conversation, "cwd": identity.AssistantDir(c.home), "launcher": "claude"}, &catalog)
	ref := ""
	for _, s := range catalog.Skills {
		if s.Name == "tidy" {
			ref = s.ID
		}
	}
	text := fmt.Sprintf(`<persona-context kind="skill" title="tidy" ref="%s">tidy</persona-context>`, ref) + "\ntidy the notes"
	c.call("assistant.send", map[string]any{"session_id": conversation, "launcher": "claude", "text": text, "origin_known": true, "skill_owner": "someone"}, nil)
	c.until("the message to wait", func() bool { return c.preview("sch").Waiting == 1 })
	if _, err := c.rewind("sch", true, c.preview("sch").Boundary); err != nil {
		t.Fatal(err)
	}
	c.got("the running question", "tidy the notes")
	if !strings.Contains(c.taken()[1], filepath.Join(dir, "SKILL.md")) {
		t.Fatalf("it lost its skill: %s", c.taken()[1])
	}
}

// A segment that is retired while messages wait for it takes none of them any more, and nothing else is sent to it: the manager
// gets each right away, with the conversation they were for.
func TestARetiredSegmentGivesUpItsHeldMessages(t *testing.T) {
	c := running(t)
	c.sendNamingFile()
	c.send("the second one")
	c.until("the messages to wait", func() bool { return c.preview("sch").Waiting == 2 })
	c.set(func() { c.noLauncher = true })
	if _, err := c.rewind("sch", true, c.preview("sch").Boundary); err != nil {
		t.Fatal(err)
	}
	c.stays("both held", func() bool { return len(c.taken()) == 1 && len(c.last().Held) == 2 })
	c.set(func() { c.noLauncher = false })
	c.call("assistant.segment.retire", map[string]any{"session_id": conversation, "segment_epoch": 2}, nil)
	c.until("none to be held", func() bool { return len(c.last().Held) == 0 })
	if taken := c.taken(); len(taken) != 1 {
		t.Fatalf("the retired segment took %q", taken)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.kept) != 2 || !strings.Contains(c.kept[0].Message.Text, "read the notes") || c.kept[1].Message.Text != "the second one" {
		t.Fatalf("the manager was given %+v", c.kept)
	}
	for _, k := range c.kept {
		if k.SessionID != conversation || k.Reason == "" {
			t.Fatalf("the manager was given %+v", k)
		}
	}
}

// Persona's own automatic Continue is for the turn that was stopped: it is not sent after the rewind, and holds up nothing.
func TestAnAutomaticContinueIsNotSentAfterARewind(t *testing.T) {
	c := running(t)
	c.call("assistant.send", map[string]any{"session_id": conversation, "launcher": "claude", "text": "Continue", "origin_known": true, "client_msg_id": "model-retry:" + conversation + ":1:1"}, nil)
	c.send("the second one")
	c.until("the messages to wait", func() bool { return c.preview("sch").Waiting == 2 })
	if _, err := c.rewind("sch", true, c.preview("sch").Boundary); err != nil {
		t.Fatal(err)
	}
	c.got("the running question", "the second one")
	c.until("none to be held", func() bool { return len(c.last().Held) == 0 })
	if len(c.kept) != 0 {
		t.Fatalf("the owner is told of %+v", c.kept)
	}
}

var newer = map[string]any{"session_id": conversation, "launcher": "claude", "text": "a newer one", "origin_known": true}

// A subagent still at work makes the conversation busy after its turn ended: the preview says so, and asking to stop is enough.
func TestStopAndRewindWithASubagentAtWork(t *testing.T) {
	c := newComputer(t, sourced())
	c.send("start a subagent")
	c.until("its answer", func() bool { return len(c.lines()) == 10 })
	dir := filepath.Join(strings.TrimSuffix(transcriptPath(c.home), ".jsonl"), "subagents")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	appendLine(filepath.Join(dir, "agent-a1.meta.json"), map[string]any{"agentType": "general-purpose", "description": "looks around", "toolUseId": "toolu_1"})
	p := c.preview("sch")
	if !p.Working {
		t.Fatalf("preview %+v", p)
	}
	if _, err := c.rewind("sch", false, p.Boundary); codeOf(err) != "rewind_busy" {
		t.Fatalf("without stopping: %v", err)
	}
	if _, err := c.rewind("sch", true, p.Boundary); err != nil {
		t.Fatal(err)
	}
	c.shows("rewound", "own", "ownA", "sup", "supA", "rel", "relA")
}

// Going further back before the next message is sent leaves out both turns for good. The second one goes to a message of the
// owner's, which a reader of the file could find out by itself if the first one had not been.
func TestRewindTwiceBeforeTheNextMessage(t *testing.T) {
	lines := sourced()
	round := prompts.RenderSupervise(prompts.Supervise{Leader: true, Background: true, Fresh: true, Entries: []prompts.SuperviseEntry{{ID: "t1", Title: "Check", Kind: "idle"}}})
	lines = append(lines, line("user", "more", "schT", "one more question"), line("assistant", "moreA", "more", "ok"),
		line("user", "again", "schT", round), line("assistant", "againA", "again", "ok")) // a round hangs beside the turn before it
	c := newComputer(t, lines)
	if all := c.lines(); len(all) != 12 {
		t.Fatalf("shows %v", all)
	}
	for _, target := range []string{"again", "more"} {
		if _, err := c.rewind(target, false, c.preview(target).Boundary); err != nil {
			t.Fatal(err)
		}
	}
	left := []string{"own", "ownA", "sup", "supA", "rel", "relA", "sch", "schA"}
	c.shows("rewound", left...)
	c.restart()
	c.shows("after a restart", left...)
	c.send("go on")
	c.until("the next message", func() bool { return len(c.taken()) == 1 && len(c.lines()) == len(left)+2 })
	all := c.lines()
	c.restart()
	c.shows("after the next message and a restart", all...)
}

func TestRewindPreviewChangesNothing(t *testing.T) {
	c := newComputer(t, sourced())
	before := c.lines()
	var got assistantwire.RewindPreview
	c.call("session.rewind_preview", map[string]any{"session_id": conversation, "target_item_id": "sup#0"}, &got)
	if got.Boundary == "" {
		t.Fatal("no boundary")
	}
	got.Boundary = ""
	if got != (assistantwire.RewindPreview{TargetItemID: "sup#0", Turns: 3, Supervision: 1, Relayed: 1}) {
		t.Fatalf("preview %+v", got)
	}
	c.shows("previewed", before...)
	c.restart()
	c.shows("previewed, after a restart", before...)
	if err := c.try("session.rewind_preview", map[string]any{"session_id": conversation, "target_item_id": "gone#0"}, nil); codeOf(err) != "rewind_mismatch" {
		t.Fatalf("an unknown item: %v", err)
	}
	c.until("the row to say that any point can be chosen", func() bool { caps := c.row().Capabilities; return caps != nil && caps.RewindAnyPoint })
}

func (c *computer) set(change func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change()
}

// stuck is running's conversation after a rewind, with two messages held that do not go in for now.
func stuck(t *testing.T) *computer {
	t.Helper()
	c := running(t, "the first one", "the second one")
	c.set(func() { c.noLauncher = true })
	if _, err := c.rewind("sch", true, c.preview("sch").Boundary); err != nil {
		t.Fatal(err)
	}
	return c
}

// While the held messages do not go in, a newer one does not go ahead of them: it is refused as busy with nothing sent, which the
// manager keeps and sends again, and then it goes in behind them.
func TestANewerMessageDoesNotPassAHeldOne(t *testing.T) {
	c := stuck(t)
	err := c.try("assistant.send", newer, nil)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "busy" || !strings.Contains(string(re.Data), `"delivered":"none"`) || len(c.taken()) != 1 || len(c.last().Held) != 2 {
		t.Fatalf("the newer one: %v; the model got %v, held %+v", err, c.taken(), c.last().Held)
	}
	c.set(func() { c.noLauncher = false })
	c.call("assistant.send", newer, nil)
	c.got("the running question", "the first one", "the second one", "a newer one")
}

// Held messages end by themselves, each once, with nobody sending anything after them: they go in as soon as they can, also in the
// node's next life, and one that cannot for five minutes is given to the manager, which lets the one behind it in.
func TestHeldMessagesEndByThemselves(t *testing.T) {
	for _, tc := range []struct {
		name string
		do   func(c *computer)
		kept bool
	}{
		{"it can go in again", func(c *computer) { c.set(func() { c.noLauncher = false }) }, false},
		{"and the node restarts", func(c *computer) { c.restart(); c.set(func() { c.noLauncher = false }) }, false},
		{"the time is up", func(c *computer) {
			c.set(func() { c.backOnGiveUp = true })
			c.age(5*time.Minute - 2*time.Second)
		}, true},
		{"and the manager does not take it at first", func(c *computer) {
			c.set(func() { c.deaf = true })
			c.age(5*time.Minute - 2*time.Second)
			c.until("the refused one to be asked for", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.refusals > 0 })
			c.restart()
			c.set(func() { c.deaf = false })
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := stuck(t)
			c.until("the first try to fail", func() bool { held := c.last().Held; return len(held) == 2 && held[0].FailedAt > 0 })
			tc.do(c)
			want := []string{"the running question", "the first one", "the second one"}
			if tc.kept {
				c.until("the manager to have the first one", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.kept) > 0 })
				c.set(func() { c.noLauncher = false })
				want = slices.Delete(want, 1, 2)
			}
			c.got(want...)
			c.until("none to be held", func() bool { return len(c.last().Held) == 0 })
			c.mu.Lock()
			defer c.mu.Unlock()
			ids := map[string]bool{}
			for _, k := range c.kept {
				ids[k.Message.ID] = true
			}
			if tc.kept && (len(ids) != 1 || c.kept[0].Message.Text != "the first one") || !tc.kept && len(c.kept) != 0 {
				t.Fatalf("the manager was given %+v", c.kept)
			}
		})
	}
}

// A message the node had given to Claude Code when it ended, before it could note that, is in the transcript under the id it was
// held with. It is not sent again, and the ones behind it are.
func TestAHeldMessageThatArrivedIsNotSentAgain(t *testing.T) {
	const id = "0b5e6f0a-1c2d-4e3f-8a9b-0c1d2e3f4a5b"
	c := newComputer(t, append(sourced(), line("user", id, "relA", "the first one"), line("assistant", "firstA", id, "ok")))
	c.stop()
	c.stored[conversation] = json.RawMessage(fmt.Sprintf(`{"launcher":"claude","cwd":%q,"origin_known":true,"pending_rewind_anchor":"relA","pending_rewind_cut_uuid":"sch",
		"pending_rewind_cut":{"from":"sch","last":"schT","keep":true},"rewind_held":[{"id":%q,"text":"the first one"},{"text":"the second one"}]}`, identity.AssistantDir(c.home), id))
	c.start()
	c.got("the second one")
	c.until("none to be held", func() bool { return len(c.last().Held) == 0 })
	if starts := c.starts(); slices.Contains(starts[len(starts)-1], "--resume-session-at") {
		t.Fatalf("it goes on from the rewind once more: %v", starts)
	}
	if shown := c.lines(); !slices.Contains(shown, id) || slices.Contains(shown, "sch") {
		t.Fatalf("shows %v", shown)
	}
}

// A message that arrives while the turn is being stopped waits for its turn before anything is held. It goes in behind what is then.
func TestAMessageSentDuringTheStopStaysBehind(t *testing.T) {
	c := running(t, "the first one", "the second one")
	boundary := c.preview("sch").Boundary
	c.put("deaf", "1") // Claude Code answers no cancel, so stopping it takes a while
	rewound := make(chan error, 1)
	go func() { _, err := c.rewind("sch", true, boundary); rewound <- err }()
	c.until("the stop to begin", func() bool { _, err := os.Stat(filepath.Join(c.home, "cancelling")); return err == nil })
	c.call("assistant.send", newer, nil)
	if err := <-rewound; err != nil {
		t.Fatal(err)
	}
	c.got("the running question", "the first one", "the second one", "a newer one")
}

// One that fails for a while for a reason that could pass is given to the manager too, so it never holds up the others for good.
func TestAHeldMessageIsGivenUpAfterAWhile(t *testing.T) {
	for _, tc := range []struct {
		name  string
		since time.Duration
		gone  bool
	}{{"a moment", time.Minute, false}, {"a while", time.Hour, true}} {
		t.Run(tc.name, func(t *testing.T) {
			c := newComputer(t, sourced())
			c.stop()
			c.noLauncher = true // what it runs is not known, and the stored state does not say either: a manager that is not ready
			c.stored[conversation] = json.RawMessage(fmt.Sprintf(`{"launcher":"claude","cwd":%q,"rewind_held":[{"text":"the first one","client_msg_id":"m1","failed_at":%d}]}`,
				identity.AssistantDir(c.home), time.Now().Add(-tc.since).Unix()))
			c.start()
			err := c.try("assistant.send", newer, nil)
			c.mu.Lock()
			defer c.mu.Unlock()
			if gone, behind := len(c.kept) == 1, codeOf(err) == "busy"; gone != tc.gone || behind == tc.gone {
				t.Fatalf("the newer one: %v; the manager was given %+v", err, c.kept)
			}
		})
	}
}

// With a manager that would not store what a rewind leaves, nothing is offered that a restart would lose: only the owner's own
// messages can be rewound to, and a running turn is not stopped, as before any point could be chosen.
func TestAnOlderManagerIsOfferedOnlyWhatItKeeps(t *testing.T) {
	c := running(t)
	c.set(func() { c.old = true })
	c.restart()
	c.until("the row without any point", func() bool {
		caps := c.row().Capabilities
		return caps != nil && caps.Rewind != nil && *caps.Rewind && !caps.RewindAnyPoint
	})
	if err := c.try("session.rewind_preview", map[string]any{"session_id": conversation, "target_item_id": "sup#0"}, nil); codeOf(err) != "rewind_unsupported" {
		t.Fatalf("a preview: %v", err)
	}
	if _, err := c.rewind("sup", false, ""); err == nil {
		t.Fatal("it went back to a message nobody typed")
	}
	c.put("hold", "")
	c.send("the next question")
	c.until("the running turn", func() bool { return len(c.taken()) == 2 })
	if _, err := c.rewind("own", true, ""); codeOf(err) != "rewind_busy" {
		t.Fatalf("a running turn: %v", err)
	}
}

// Until the manager has said that it stores what a rewind leaves, any point is not offered, only what was before. Once it has, the row
// is published again with it.
func TestAnyPointIsOfferedOnceTheManagerKeepsIt(t *testing.T) {
	c := newComputer(t, sourced())
	c.stop()
	gate, asked := make(chan struct{}), make(chan struct{})
	c.set(func() { c.loadGate, c.loadAsked, c.rows = gate, asked, map[string]proto.Session{} })
	c.startAsync()
	<-asked
	c.call("node.info", map[string]any{}, nil) // as a manager begins: the node knows its Claude Code from then on
	var list struct {
		Sessions []proto.Session `json:"sessions"`
	}
	c.call("sessions.list", map[string]any{}, &list)
	if len(list.Sessions) != 1 || list.Sessions[0].Capabilities == nil || !list.Sessions[0].Capabilities.EditInPlace {
		t.Fatalf("it offers less than before: %d listed", len(list.Sessions))
	}
	if list.Sessions[0].Capabilities.RewindAnyPoint {
		t.Fatal("any point is offered before the manager answered")
	}
	c.set(func() { c.loadGate = nil })
	close(gate)
	c.configure()
	c.until("the row to offer any point", func() bool { caps := c.row().Capabilities; return caps != nil && caps.RewindAnyPoint })
}
