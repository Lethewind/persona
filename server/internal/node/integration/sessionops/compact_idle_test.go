package sessionops_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

var idlePolicy = assistantwire.IdleCompaction{Enabled: true, IdleMinutes: 30, ContextTokens: 300_000}

const (
	boundary90K = `{"type":"system","subtype":"compact_boundary","compact_metadata":{"post_tokens":90000}}`
	turnOver    = `{"type":"result","subtype":"success"}`
	wake        = "background wake"
)

// idleTalk is a conversation on Claude Code the user left an hour ago with a full context. The manager gives it back to
// a node that starts; its process starts with the next message.
type idleTalk struct {
	*testNode
	claude *claudeCLI
	policy assistantwire.IdleCompaction
	role   map[string]any // what the manager says the conversation is, with each message
}

// anHourAgo is the clock of a conversation the user left then, with a context the policy compacts.
func anHourAgo(policy assistantwire.IdleCompaction) recordwire.IdleCompactionState {
	return recordwire.IdleCompactionState{Policy: policy, Since: time.Now().Add(-time.Hour), Tokens: policy.ContextTokens}
}

func newIdleTalk(t *testing.T, policy assistantwire.IdleCompaction, role string) *idleTalk {
	t.Helper()
	quietSkills(t)
	i := &idleTalk{policy: policy, role: map[string]any{}}
	state := map[string]any{"launcher": "claude", "idle_compaction": anHourAgo(policy)}
	if role != "" {
		i.role[role], state[role] = true, true
	}
	i.testNode = rested(t, state)
	i.claude = i.installClaude(func(*cliRun, string) {})
	i.configure()
	return i
}

// delivers is a message to the conversation, by kind; "" is the user's own.
func (i *idleTalk) delivers(kind, text string, more map[string]any) <-chan reply {
	params := map[string]any{"text": text, "origin_known": true, "idle_compaction": i.policy}
	maps.Copy(params, i.role)
	if kind != "" {
		params["message_source"] = proto.MessageSource{Kind: kind}
	}
	maps.Copy(params, more)
	done := make(chan reply, 1)
	go func() { done <- i.ask("assistant.send", resting, params) }()
	return done
}

func (i *idleTalk) wrote(part string) (n int) {
	for _, run := range i.claude.all() {
		n += len(run.read(part))
	}
	return n
}

func (i *idleTalk) says(lines ...string) {
	for _, l := range lines {
		i.claude.last().says(line(l))
	}
}

// compactsFirst waits for the compaction the message has to wait for, the nth so far.
func (i *idleTalk) compactsFirst(nth int, text string) {
	i.t.Helper()
	before := i.wrote(text)
	i.until("/compact", func() bool { return i.wrote(`"/compact"`) == nth })
	if i.wrote(text) != before {
		i.t.Fatal("the message was written before the compaction")
	}
}

func (i *idleTalk) taken(done <-chan reply) {
	i.t.Helper()
	if got := i.answered(done); got.result == "" {
		i.t.Fatalf("the message was refused: %+v", got)
	}
}

func (i *idleTalk) answered(done <-chan reply) reply {
	i.t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(patience):
		i.t.Fatal("the message was not answered")
		return reply{}
	}
}

// clock is the conversation's idle clock as the manager has it.
func (i *idleTalk) clock() (c recordwire.IdleCompactionState) {
	i.t.Helper()
	raw, _ := json.Marshal(i.stored(resting)["idle_compaction"])
	if err := json.Unmarshal(raw, &c); err != nil {
		i.t.Fatal(err)
	}
	return c
}

// ages starts the node anew with the clocks turned back.
func (i *idleTalk) ages(idle func(*recordwire.IdleCompactionState), finished time.Duration) {
	i.t.Helper()
	i.restart(func(saved map[string]any) {
		throughTheHub(i.t)(saved)
		state := saved[resting].(map[string]any)
		clock := i.clock()
		if c := i.compaction(resting); c != nil && finished > 0 {
			at := time.Now().Add(-finished)
			c.StartedAt, c.FinishedAt = at.Add(-time.Second), &at
			clock.AttemptStartedAt = c.StartedAt
			state["compaction"] = c
		}
		if idle != nil {
			idle(&clock)
		}
		state["idle_compaction"] = clock
	})
	i.configure()
}

// A message nobody waits for, to a conversation the user left long ago with a large context, has the context compacted
// first. It goes in once the compaction is over, not at its boundary, and once. That is so for the main conversation and
// a leader's, whatever sends the message, by the limits of the manager's policy.
func TestCompactIdleBeforeAMessage(t *testing.T) {
	for _, c := range []struct {
		kind, role string
		policy     assistantwire.IdleCompaction
	}{
		{proto.SourceSupervision, "is_main", idlePolicy},
		{proto.SourceFollowup, "is_main", idlePolicy},
		{proto.SourcePatrol, "is_main", idlePolicy},
		{proto.SourceConversation, "is_main", idlePolicy},
		{proto.SourceSupervision, "is_leader", idlePolicy},
		{proto.SourceSupervision, "is_main", assistantwire.IdleCompaction{Enabled: true, IdleMinutes: 5, ContextTokens: 25_000}},
	} {
		t.Run(fmt.Sprintf("%s %s %d", c.role, c.kind, c.policy.ContextTokens), func(t *testing.T) {
			i := newIdleTalk(t, c.policy, c.role)
			done := i.delivers(c.kind, wake, nil)
			i.compactsFirst(1, wake)
			i.says(boundary90K)
			i.until("the boundary", func() bool { return i.clock().Tokens == 90_000 })
			if len(done) != 0 || i.wrote(wake) != 0 {
				t.Fatal("the message went in at the boundary")
			}
			i.says(turnOver)
			i.taken(done)
			i.until("the message", func() bool { return i.wrote(wake) == 1 })
			if got := i.compaction(resting); i.wrote(`"/compact"`) != 1 || got.State != proto.CompactionDone {
				t.Fatalf("%d compactions, the last %+v", i.wrote(`"/compact"`), got)
			}
		})
	}
}

// Nothing is compacted for the user, who is there now, and nothing in a conversation the manager does not say is the
// main one or a leader's, whatever policy comes with the message. A task's report is not the user, a report the user
// pasted is.
func TestCompactIdleOfWhom(t *testing.T) {
	report := prompts.RenderTaskNotice(prompts.TaskNotice{Title: "Example task", State: "done", Text: "Ready for review."})
	for _, c := range []struct {
		name, role, kind, text string
		compacts               bool
	}{
		{"the user", "is_main", "", "hello there", false},
		{"a side conversation", "", proto.SourceSupervision, wake, false},
		{"a task's report", "is_main", "", report, true},
		{"a report the user pasted", "is_main", "", prompts.ProtectUserMessage(report), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			i := newIdleTalk(t, idlePolicy, c.role)
			before := time.Now().Add(-time.Second)
			done := i.delivers(c.kind, c.text, nil)
			if c.compacts {
				i.until("/compact", func() bool { return i.wrote(`"/compact"`) == 1 })
				i.says(boundary90K, turnOver)
			}
			i.taken(done)
			if got := i.wrote(`"/compact"`); (got == 1) != c.compacts {
				t.Fatalf("%d compactions", got)
			}
			if since := i.clock().Since; c.name == "the user" && since.Before(before) {
				t.Fatalf("the clock still says the user left at %s", since)
			}
		})
	}
}

// The user is back from the moment their message comes, also while another one holds the conversation.
func TestCompactIdleTheUserIsBack(t *testing.T) {
	i := newIdleTalk(t, idlePolicy, "is_main")
	holding := i.delivers(proto.SourceSupervision, wake, nil)
	i.compactsFirst(1, wake)
	before := time.Now()
	users := i.delivers("", "I am back", nil)
	i.until("the user's receipt", func() bool { return !i.clock().Since.Before(before) })
	if len(users) != 0 || len(holding) != 0 {
		t.Fatal("a message went in while the conversation compacts")
	}
	i.says(boundary90K, turnOver)
	i.taken(holding)
	i.taken(users)
}

// One attempt is made for each time the user is away: a compaction that did nothing is not tried again, also after the
// node started anew. A context that shrank starts the clock again, by what the last request really held. It takes both
// another absence and a large context to compact again.
func TestCompactIdleOnce(t *testing.T) {
	i := newIdleTalk(t, idlePolicy, "is_main")
	done := i.delivers(proto.SourceSupervision, wake, nil)
	i.compactsFirst(1, wake)
	i.says(`{"type":"result","subtype":"success","result":"Not enough messages to compact."}`)
	i.taken(done)
	i.says(turnOver)
	i.until("the turn's end", func() bool { return i.row(resting).Status == proto.StatusDone })

	i.ages(nil, 0)
	i.taken(i.delivers(proto.SourceSupervision, wake, nil))
	i.until("the message", func() bool { return i.wrote(wake) == 2 })
	if got := i.wrote(`"/compact"`); got != 1 {
		t.Fatalf("%d compactions in one absence", got)
	}

	uses := func(cached int) {
		i.says(fmt.Sprintf(`{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":1000,"cache_read_input_tokens":%d,"cache_creation_input_tokens":9000}}}}`, cached),
			`{"type":"result","subtype":"success","modelUsage":{"test-model":{"inputTokens":9000000}}}`)
	}
	uses(80_000)
	i.until("the small context", func() bool { return i.clock().Tokens == 90_000 })
	if clock := i.clock(); clock.Attempted || time.Since(clock.Since) > time.Minute {
		t.Fatalf("the clock did not start again: %+v", clock)
	}
	i.taken(i.delivers(proto.SourceSupervision, wake, nil))
	i.until("the message", func() bool { return i.wrote(wake) == 3 })
	uses(290_001)
	i.until("the large context", func() bool { return i.clock().Tokens == 300_001 })
	i.taken(i.delivers(proto.SourceSupervision, wake, nil))
	if got := i.wrote(`"/compact"`); got != 1 {
		t.Fatal("compacted although the user was there a moment ago")
	}
	i.until("the message", func() bool { return i.wrote(wake) == 4 })
	i.says(turnOver)

	i.ages(func(clock *recordwire.IdleCompactionState) { clock.Since = time.Now().Add(-31 * time.Minute) }, 0)
	done = i.delivers(proto.SourceSupervision, wake, nil)
	i.compactsFirst(2, wake)
	i.says(boundary90K, turnOver)
	i.taken(done)
}

// A compaction the provider failed is tried once more, some minutes later, and then no more in this absence. No message
// is lost over it.
func TestCompactIdleTriedOnceMore(t *testing.T) {
	const gateway = `{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["Error during compaction: 502 Bad Gateway"]}`
	const empty = `{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["Error during compaction: summarization produced empty response"]}`
	i := newIdleTalk(t, idlePolicy, "is_main")
	fails := func(nth int, with string) {
		t.Helper()
		done := i.delivers(proto.SourceSupervision, wake, nil)
		i.compactsFirst(nth, wake)
		i.says(with)
		i.taken(done)
		i.says(turnOver)
		if got := i.compaction(resting); got.State != proto.CompactionFailed || !strings.Contains(with, got.Error) {
			t.Fatalf("the compaction is %+v", got)
		}
	}
	goesIn := func(compactions int) {
		t.Helper()
		before := i.wrote(wake)
		i.taken(i.delivers(proto.SourceSupervision, wake, nil))
		i.until("the message", func() bool { return i.wrote(wake) == before+1 })
		if got := i.wrote(`"/compact"`); got != compactions {
			t.Fatalf("%d compactions, want %d", got, compactions)
		}
		i.says(turnOver)
	}
	fails(1, gateway)
	goesIn(1)
	i.ages(nil, 10*time.Minute)
	fails(2, empty)
	i.ages(nil, 10*time.Minute)
	goesIn(2)
	if got := i.wrote(wake); got != 4 {
		t.Fatalf("%d messages went in, want 4", got)
	}
}

// A message that comes while the conversation compacts is refused at once, for the manager to bring again. It is
// refused until the compaction is over, not at its boundary, and then goes in once, however often it is brought.
func TestCompactIdleRefusedMeanwhile(t *testing.T) {
	i := newIdleTalk(t, idlePolicy, "is_main")
	first := i.delivers(proto.SourceSupervision, "the first", nil)
	i.compactsFirst(1, "the first")
	i.says(boundary90K, turnOver)
	i.taken(first)
	i.says(turnOver)
	i.until("the turn's end", func() bool { return i.row(resting).Status == proto.StatusDone })

	read(t, i.ask(compactAssistant, resting, nil), done)
	i.until("/compact", func() bool { return i.wrote(`"/compact"`) == 2 })
	brings := func() reply {
		return i.answered(i.delivers(proto.SourceSupervision, wake, map[string]any{"once_id": "example-idle-compaction-relay"}))
	}
	refusedWith(t, brings(), "compacting")
	refusedWith(t, brings(), "compacting")
	i.says(boundary90K)
	refusedWith(t, brings(), "compacting")
	if i.wrote(wake) != 0 || i.wrote(`"/compact"`) != 2 {
		t.Fatalf("%d messages, %d compactions", i.wrote(wake), i.wrote(`"/compact"`))
	}
	i.says(turnOver)
	i.untilCompacted(resting, proto.CompactionDone, "")
	for range 2 {
		if got := brings(); got.result == "" {
			t.Fatalf("%+v", got)
		}
	}
	if i.wrote(wake) != 1 || i.wrote(`"/compact"`) != 2 {
		t.Fatalf("%d messages, %d compactions", i.wrote(wake), i.wrote(`"/compact"`))
	}
}

// full is a conversation at rest that used 190,000 tokens of a window of 200,000.
func full(t *testing.T) (*talks, *cliRun) {
	t.Helper()
	quietSkills(t)
	unsetWindows(t)
	t.Setenv(autoWindow, "200000")
	n := startNode(t, nil)
	n.configure()
	c := n.talk("claude", startAssistantDir())
	run := c.begins("hello", nil)
	run.says(line(`{"type":"stream_event","event":{"type":"message_start","message":{"model":"small-model","usage":{"input_tokens":10,"cache_read_input_tokens":189990}}},"parent_tool_use_id":null}`))
	run.says(line(`{"type":"result","subtype":"success","result":"ok","modelUsage":{"small-model":{"inputTokens":10,"cacheReadInputTokens":189990,"contextWindow":200000}}}`))
	n.until("the turn's end", func() bool { return n.row(c.id).Status == proto.StatusDone })
	return c, run
}

func ifFull(more map[string]any) map[string]any {
	params := map[string]any{"compact_if_full": true}
	maps.Copy(params, more)
	return params
}

// A message may ask for a compaction when the context is nearly full. The compaction comes first, and the message goes
// in after it.
func TestCompactIfFull(t *testing.T) {
	c, run := full(t)
	done := make(chan reply, 1)
	go func() { done <- c.sends("the next step", ifFull(map[string]any{"client_msg_id": "full-1"})) }()
	c.until("/compact", func() bool { return len(run.read(`"/compact"`)) == 1 })
	if len(run.read("the next step")) != 0 {
		t.Fatal("the message was written before the compaction")
	}
	run.says(line(boundary90K))
	run.says(line(turnOver))
	if got := <-done; got.result == "" {
		t.Fatalf("%+v", got)
	}
	c.until("the message", func() bool { return len(run.read("the next step")) == 1 })
	if got := len(run.read(`"/compact"`)); got != 1 {
		t.Fatalf("%d compactions", got)
	}
}

// In a turn nothing is compacted for it and the message is taken as any other, also when it is not sent to the assistant
// by name. While the conversation compacts it is refused, with nothing of it delivered.
func TestCompactIfFullMeanwhile(t *testing.T) {
	for _, method := range []string{"assistant.send", "session.send"} {
		t.Run(method+" in a turn", func(t *testing.T) {
			c, run := full(t)
			c.begins("a long one", nil)
			got := c.ask(method, c.id, ifFull(map[string]any{"text": "meanwhile", "origin_known": true, "client_msg_id": "full-2"}))
			var taken struct {
				Queued  bool `json:"queued"`
				Written bool `json:"written"`
			}
			if got.result == "" || json.Unmarshal([]byte(got.result), &taken) != nil {
				t.Fatalf("%+v", got)
			}
			if len(run.read("meanwhile")) == 0 && !taken.Queued && !taken.Written {
				t.Fatalf("neither delivered nor queued: %+v", got)
			}
			if len(run.read(`"/compact"`)) != 0 {
				t.Fatal("compacted in a turn")
			}
		})
	}
	t.Run("compacting", func(t *testing.T) {
		c, run := full(t)
		read(t, c.ask(compactAssistant, c.id, nil), done)
		c.until("/compact", func() bool { return len(run.read(`"/compact"`)) == 1 })
		got := c.sends("refused", ifFull(map[string]any{"client_msg_id": "full-3"}))
		if refusedWith(t, got, assistantwire.CodeConversationCompacting); !strings.Contains(got.data, `"delivered":"none"`) {
			t.Fatalf("%+v", got)
		}
		if len(run.read("refused")) != 0 || len(run.read(`"/compact"`)) != 1 {
			t.Fatal("the refused message was written, or compacted again")
		}
	})
}

// Another agent's message waits for the compaction too: it is refused for now, and taken once the compaction is over.
func TestCompactHoldsAnotherAgentsMessage(t *testing.T) {
	c, run := full(t)
	read(t, c.ask(compactAssistant, c.id, nil), done)
	c.until("/compact", func() bool { return len(run.read(`"/compact"`)) == 1 })
	sends := func() reply {
		return c.ask("session.a2a.send", c.id, map[string]any{"text": "from another agent", "origin_known": true, "a2a_wake_on_send": true})
	}
	refusedWith(t, sends(), "a2a_session_busy")
	run.says(line(boundary90K))
	run.says(line(turnOver))
	c.untilCompacted(c.id, proto.CompactionDone, "")
	if got := sends(); got.result == "" {
		t.Fatalf("%+v", got)
	}
	c.until("the message", func() bool { return len(run.read("from another agent")) == 1 })
}

// The manager's policy is kept for the main conversation, and not for an Inbox one, whose origin and mode stay its own.
func TestCompactIdlePolicyKept(t *testing.T) {
	quietSkills(t)
	for _, c := range []struct {
		origin, mode string
		main         bool
	}{{"user", proto.ModeBypass, true}, {"inbox", proto.ModeDefault, false}} {
		t.Run(c.origin, func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			talk := n.talk("claude", startAssistantDir())
			talk.says("hello", map[string]any{"origin": c.origin, "is_main": c.main, "permission_mode": proto.ModeBypass, "idle_compaction": idlePolicy})
			state := n.stored(talk.id)
			if main, _ := state["is_main"].(bool); main != c.main || state["origin"] != c.origin || state["app_mode"] != c.mode {
				t.Fatalf("saved %v", state)
			}
			raw, _ := json.Marshal(state["idle_compaction"])
			var clock *recordwire.IdleCompactionState
			if err := json.Unmarshal(raw, &clock); err != nil || (clock != nil) != c.main || clock != nil && clock.Policy != idlePolicy {
				t.Fatalf("the policy kept is %s", raw)
			}
		})
	}
}

// A leader's conversation is held to the manager's window as the main one is. Whether it is a leader's is no reason for
// another process.
func TestCompactWindowOfALeader(t *testing.T) {
	quietSkills(t)
	unsetWindows(t)
	n := startNode(t, nil)
	n.configure()
	c := n.talk("claude", startAssistantDir())
	c.launcher = "gw"
	t.Setenv(managedRuns, "claude")
	n.must("launchers.managed", map[string]any{"launchers": []proto.ManagedLauncher{{Name: "gw", Model: "big", Models: []proto.ProviderModel{{ID: "big", ContextWindow: 1_000_000}}}}})
	leads := map[string]any{"is_leader": true, "main_compact_window": 400_000, "model_fingerprint": "fp"}
	run := c.says("hello", leads)
	state := n.stored(c.id)
	if main, _ := state["is_main"].(bool); run.env(autoWindow) != "400000" || main || state["is_leader"] != true || state["main_compact_window"] != 400_000.0 {
		t.Fatalf("it runs with %s, saved %v", run.env(autoWindow), state)
	}
	leads["is_leader"] = false
	if c.says("no leader any more", leads) != run {
		t.Fatal("another role started another process")
	}
}
