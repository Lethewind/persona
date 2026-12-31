package sessionops_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// said is a transcript of Claude Code as it grows, each line hanging from another.
type said struct {
	version string
	lines   []string
}

func (s *said) add(v map[string]any) *said {
	if s.version != "" {
		v["version"] = s.version
	}
	raw, _ := json.Marshal(v)
	s.lines = append(s.lines, string(raw))
	return s
}

func (s *said) hangs(id, parent string, v map[string]any) *said {
	v["uuid"], v["parentUuid"] = id, any(parent)
	if parent == "" {
		v["parentUuid"] = nil
	}
	return s.add(v)
}

func (s *said) user(id, parent, text string) *said {
	return s.hangs(id, parent, map[string]any{"type": "user", "sessionId": resting, "message": map[string]any{"role": "user", "content": text}})
}

func (s *said) reply(id, parent string) *said {
	return s.hangs(id, parent, map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant",
		"content": []any{map[string]any{"type": "text", "text": "ok"}}, "stop_reason": "end_turn"}})
}

func (s *said) over(id, parent string) *said {
	return s.hangs(id, parent, map[string]any{"type": "system", "subtype": "turn_duration"})
}

// threeQuestions is a conversation of three turns: u1 → a1 → t1 → u2 → …
func threeQuestions(version string) *said {
	s := &said{version: version}
	return s.user("u1", "", "first question").reply("a1", "u1").over("t1", "a1").
		user("u2", "t1", "second question").reply("a2", "u2").over("t2", "a2").
		user("u3", "t2", "third question").reply("a3", "u3").over("t3", "a3")
}

const rewinds = "2.1.322" // the first Claude Code that can start at an earlier message

// rewound is a conversation at rest on Claude Code with a transcript to go back in.
type rewound struct {
	*testNode
	claude *claudeCLI
}

func newRewound(t *testing.T, transcript *said, state map[string]any) *rewound {
	t.Helper()
	quietSkills(t)
	saved := map[string]any{"launcher": "claude"}
	for k, v := range state {
		saved[k] = v
	}
	r := &rewound{testNode: rested(t, saved)}
	writeClaudeTranscript(t, os.Getenv("HOME"), startAssistantDir(), resting, transcript.lines...)
	r.claude = r.installClaude(nil)
	r.configure()
	return r
}

func (n *testNode) rewinds(id string, more map[string]any) reply {
	params := map[string]any{"restore": "conversation"}
	for k, v := range more {
		params[k] = v
	}
	return n.ask("session.rewind", id, params)
}

type rewindResult struct {
	Prompt       string `json:"prompt"`
	CodeRestored bool   `json:"code_restored"`
	InputCleared bool   `json:"input_cleared"`
	First        bool   `json:"first_message"`
	Anchor       string `json:"anchor_uuid"`
	History      string `json:"history"`
}

func wentBack(t *testing.T, got reply) (r rewindResult) {
	t.Helper()
	if got.result == "" || json.Unmarshal([]byte(got.result), &r) != nil {
		t.Fatalf("session.rewind: %+v", got)
	}
	if r.CodeRestored {
		t.Fatalf("a conversation's rewind restored code: %s", got.result)
	}
	return r
}

type itemPage struct {
	Items []proto.Item `json:"items"`
	Span  struct {
		History string `json:"history"`
	} `json:"span"`
	History string `json:"history"`
}

func (n *testNode) items(id string) (p itemPage) {
	n.t.Helper()
	got := n.ask("session.items", id, map[string]any{"limit": 100})
	if got.result == "" || json.Unmarshal([]byte(got.result), &p) != nil {
		n.t.Fatalf("session.items: %+v", got)
	}
	if p.History == "" {
		p.History = p.Span.History
	}
	return p
}

func (p itemPage) has(prefix string) bool {
	return slices.ContainsFunc(p.Items, func(it proto.Item) bool { return strings.HasPrefix(it.ID, prefix) })
}

// pendingRewind is what the next message is to do about a rewind: where to start, what goes, or that all does.
func (n *testNode) pendingRewind() [3]any {
	n.t.Helper()
	state := n.stored(resting)
	return [3]any{state["pending_rewind_anchor"], state["pending_rewind_cut_uuid"], state["pending_rewind_reset"]}
}

var nothingPending = [3]any{}

func (r *rewound) sends(text string, more map[string]any) reply {
	params := map[string]any{"text": text, "origin_known": true}
	for k, v := range more {
		params[k] = v
	}
	return r.ask("assistant.send", resting, params)
}

func (r *rewound) takes(text string) *cliRun {
	r.t.Helper()
	if got := r.sends(text, nil); got.result == "" {
		r.t.Fatalf("%s: %+v", text, got)
	}
	r.until("the message "+text, func() bool {
		return slices.ContainsFunc(r.claude.all(), func(run *cliRun) bool { return len(run.read(text)) > 0 })
	})
	return r.claude.last()
}

func (r *rewound) atRest() {
	r.t.Helper()
	r.until("the turn's end", func() bool { return r.row(resting).Status == proto.StatusDone })
}

// Going back to a message takes it and what followed out of the history at once, whether a process of the conversation
// is at rest or none runs. The process ends. The next message starts one at the answer before, with everything the
// conversation has, also when the node started anew in between; then the rewind is over.
func TestRewindClaude(t *testing.T) {
	for _, c := range []struct {
		name           string
		live, restarts bool
	}{{"at rest", true, false}, {"no process", false, false}, {"the node starts anew", false, true}} {
		t.Run(c.name, func(t *testing.T) {
			r := newRewound(t, threeQuestions(rewinds), nil)
			var before *cliRun
			if c.live {
				before = r.takes("fourth question")
				r.atRest()
			}
			history := r.items(resting).History
			got := wentBack(t, r.rewinds(resting, map[string]any{"target_item_id": "u2#0", "expected_history": history, "reason": proto.RewindReasonEdit}))
			if got.Prompt != "second question" || got.First || got.Anchor != "a1" {
				t.Fatalf("went back as %+v", got)
			}
			if c.live {
				r.until("the process to end", func() bool { return gone(before) })
			}
			if r.pendingRewind() != [3]any{"a1", "u2", nil} {
				t.Fatalf("saved %v", r.pendingRewind())
			}
			hidden := func() {
				t.Helper()
				page := r.items(resting)
				if page.has("u2#") || page.has("u3#") || !page.has("u1#") || page.History == history {
					t.Fatalf("the history is %+v", page)
				}
			}
			hidden()
			if c.restarts {
				r.restart(throughTheHub(t))
				r.configure()
				hidden()
			}
			run := r.takes("edited second question")
			if run.flag("--resume") != resting || run.flag("--resume-session-at") != "a1" {
				t.Fatalf("started as %q", run.Args)
			}
			r.untilStored("the rewind to be over", resting, func(map[string]any) bool { return r.pendingRewind() == nothingPending })
			if c.live && run.flag("--tools") != before.flag("--tools") {
				t.Fatalf("it goes on with the tools %s, had %s", run.flag("--tools"), before.flag("--tools"))
			}
			if n := len(r.claude.all()); c.live && n != 2 || !c.live && n != 1 {
				t.Fatalf("%d processes", n)
			}
		})
	}
}

// Going back to the first message starts the conversation over under its id.
func TestRewindClaudeToTheFirstMessage(t *testing.T) {
	first := &said{version: rewinds}
	r := newRewound(t, first.user("u1", "", "first message only").reply("a1", "u1").over("t1", "a1"), nil)
	got := wentBack(t, r.rewinds(resting, map[string]any{"target_item_id": "u1#0", "reason": proto.RewindReasonEdit}))
	if !got.First || got.Anchor != "" || r.pendingRewind() != [3]any{nil, "u1", true} {
		t.Fatalf("went back as %+v, saved %v", got, r.pendingRewind())
	}
	if page := r.items(resting); len(page.Items) != 0 {
		t.Fatalf("the history is %+v", page)
	}
	run := r.takes("brand new first message")
	if run.flag("--session-id") != resting || slices.Contains(run.Args, "--resume") || slices.Contains(run.Args, "--resume-session-at") {
		t.Fatalf("started as %q", run.Args)
	}
	r.untilStored("the rewind to be over", resting, func(map[string]any) bool { return r.pendingRewind() == nothingPending })
}

// What was compacted is no longer there to go back to: the list marks it, and the refusal says so in the user's words.
// The process that runs stays. What came after the compaction hangs from its summary.
func TestRewindClaudeBeforeACompaction(t *testing.T) {
	compacted := &said{version: rewinds}
	compacted.user("u1", "", "early question").reply("a1", "u1").over("t1", "a1").
		add(map[string]any{"type": "system", "subtype": "compact_boundary", "uuid": "cb1", "parentUuid": nil, "logicalParentUuid": "t1",
			"compactMetadata": map[string]any{"trigger": "auto", "preTokens": 300000}}).
		hangs("cs1", "cb1", map[string]any{"type": "user", "isCompactSummary": true, "message": map[string]any{"role": "user", "content": "Compacted summary"}}).
		user("u2", "cs1", "later question").reply("a2", "u2")
	r := newRewound(t, compacted, nil)
	run := r.takes("another turn")
	r.atRest()
	got := r.rewinds(resting, map[string]any{"target_item_id": "u1#0"})
	refusedWith(t, got, proto.CodeRewindBeforeCompact)
	if gone(run) {
		t.Fatal("a refused rewind ended the process")
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		body := apierr.LocalizedBody(http.StatusConflict, got.code, &rpc.Error{Code: got.code, Message: got.message, Data: json.RawMessage(got.data)}, lang)
		if msg, _ := body["error"].(string); msg == "" || strings.Contains(msg, "compact_boundary") || strings.Contains(msg, "parentUuid") {
			t.Errorf("%s: the user reads %q", lang, msg)
		}
	}
	for _, it := range r.items(resting).Items {
		early := strings.HasPrefix(it.ID, "u1#") || strings.HasPrefix(it.ID, "a1#")
		if later := strings.HasPrefix(it.ID, "u2#") || strings.HasPrefix(it.ID, "a2#"); (early || later) && it.BeforeCompact != early {
			t.Errorf("%s: before_compact = %v", it.ID, it.BeforeCompact)
		}
	}
	if got := wentBack(t, r.rewinds(resting, map[string]any{"target_item_id": "u2#0"})); got.Anchor != "cs1" {
		t.Fatalf("went back as %+v", got)
	}
}

// A Claude Code that does not find the message to start at starts nothing else in its place: the message is refused and
// the rewind stays to be done.
func TestRewindClaudeNotFound(t *testing.T) {
	r := newRewound(t, threeQuestions(rewinds), nil)
	r.claude.begins = func(run *cliRun) bool {
		if run.flag("--resume-session-at") == "" {
			return true
		}
		run.says(line(`{"type":"result","subtype":"error_during_execution","duration_ms":0,"is_error":true,"num_turns":0,"stop_reason":null,"session_id":"` + resting +
			`","errors":["No message found with message.uuid of: x"]}`))
		run.exits()
		return false
	}
	wentBack(t, r.rewinds(resting, map[string]any{"target_item_id": "u2#0"}))
	refusedWith(t, r.sends("must fail closed", nil), "rewind_failed")
	if n := len(r.claude.all()); n != 1 {
		t.Fatalf("%d processes, want no second try", n)
	}
	if r.pendingRewind() != [3]any{"a1", "u2", nil} {
		t.Fatalf("saved %v", r.pendingRewind())
	}
}

// Claude Code starts at an earlier message only without a terminal: that one process has none, and the next one is back
// in the terminal the user can open.
func TestRewindInteractiveClaude(t *testing.T) {
	quietSkills(t)
	n := rested(t, map[string]any{"launcher": "claude"})
	writeClaudeTranscript(t, os.Getenv("HOME"), startAssistantDir(), resting, threeQuestions(rewinds).lines...)
	terminal := n.installInteractiveClaude(nil)
	n.configure()
	r := &rewound{testNode: n, claude: terminal}
	wentBack(t, r.rewinds(resting, map[string]any{"target_item_id": "u2#0"}))
	interactive := map[string]any{"claude_interactive": true}
	if got := r.sends("edited second question", interactive); got.result == "" {
		t.Fatalf("%+v", got)
	}
	r.until("the turn without a terminal", func() bool { return len(terminal.printed.all()) == 1 })
	if run := terminal.printed.last(); run.flag("--resume-session-at") != "a1" || len(terminal.all()) != 0 {
		t.Fatalf("started as %q, %d in a terminal", run.Args, len(terminal.all()))
	}
	r.atRest()
	terminal.printed.last().exits()
	r.until("the process to be forgotten", func() bool { return r.row(resting).SessionID == "" })
	if got := r.sends("the next one", interactive); got.result == "" {
		t.Fatalf("%+v", got)
	}
	r.until("the next turn in the terminal", func() bool { return len(terminal.all()) == 1 && len(terminal.last().read("the next one")) == 1 })
}

// What cannot be gone back to, and when: nothing is saved for it.
func TestRewindClaudeRefusals(t *testing.T) {
	supervision := prompts.RenderSupervise(prompts.Supervise{Level: "info", Leader: true, Background: true, Fresh: true,
		Entries: []prompts.SuperviseEntry{{ID: "t1", Title: "Check", Kind: "idle"}}})
	second := map[string]any{"target_item_id": "u2#0"}
	for _, c := range []struct {
		name, version string // of the transcript
		installed     string
		state         map[string]any
		ask           map[string]any
		code, says    string
	}{
		{"a supervision round to edit", rewinds, "", nil, map[string]any{"target_item_id": "sup1#0", "reason": proto.RewindReasonEdit}, "rewind_unsupported", "Only your own messages"},
		{"a history that moved on", rewinds, "", nil, map[string]any{"target_item_id": "u2#0", "expected_history": "stale.history.token"}, "rewind_mismatch", ""},
		{"with the code", rewinds, "", nil, map[string]any{"target_item_id": "u2#0", "restore": "code_and_conversation"}, "rewind_unsupported", "conversation-only rewind"},
		{"a retired segment", rewinds, "", map[string]any{"segment_retired": true}, second, proto.CodeRewindRetiredSegment, ""},
		{"a guest", rewinds, "", map[string]any{"guest": []string{"kb_search"}}, second, "rewind_unsupported", "Guest conversations"},
		{"an older transcript", "2.1.300", "2.1.300", nil, second, "rewind_unsupported", rewinds},
		{"an older Claude Code", "", "2.1.300", nil, second, "rewind_unsupported", rewinds},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.installed != "" {
				t.Setenv(claudeVersion, c.installed)
			}
			r := newRewound(t, threeQuestions(c.version).user("sup1", "a1", supervision).reply("sup1a", "sup1"), c.state)
			got := r.rewinds(resting, c.ask)
			if refusedWith(t, got, c.code); !strings.Contains(got.message, c.says) {
				t.Fatalf("%+v, want it to say %q", got, c.says)
			}
			if r.stored(resting) != nil && r.pendingRewind() != nothingPending {
				t.Fatalf("saved %v", r.pendingRewind())
			}
		})
	}
	t.Run("a turn, and a message that waits", func(t *testing.T) {
		q := startClaudeQueue(t, "queued follow-up")
		back := map[string]any{"prompt": "hello", "occurrence": 1}
		refusedWith(t, q.rewinds(q.id, back), "rewind_busy")
		q.claude.last().says(line(turnOver)) // the turn is over, Claude Code has not started the message that waits
		q.until("the turn's end", func() bool { return q.row(q.id).Status == proto.StatusDone })
		refusedWith(t, q.rewinds(q.id, back), "rewind_busy")
	})
}

// may is what the list says can be done about a conversation's past.
func may(s proto.Session) [4]bool {
	is := func(b *bool) bool { return b != nil && *b }
	if s.Capabilities == nil {
		return [4]bool{}
	}
	return [4]bool{is(s.Capabilities.Rewind), is(s.Capabilities.RewindCode), s.Capabilities.EditInPlace, s.Capabilities.RewindAnyPoint}
}

// The list offers what a rewind would do: for a conversation at rest that no process runs too, not for an Inbox one, and
// not on a Claude Code that cannot. Any point of the past can be gone back to on Claude Code alone.
func TestRewindOffered(t *testing.T) {
	const codexID = codexThread
	for _, c := range []struct {
		name, launcher, version string
		more                    map[string]any
		want                    [4]bool // rewind, code, edit in place, any point
	}{
		{"Claude Code", "claude", rewinds, nil, [4]bool{true, false, true, true}},
		{"an older Claude Code", "claude", "2.1.300", nil, [4]bool{}},
		{"an Inbox conversation", "claude", "2.1.353", map[string]any{"origin": "inbox"}, [4]bool{}},
		{"Codex", "codex", "2.1.353", nil, [4]bool{true, false, true, false}},
		{"an Inbox conversation on Codex", "codex", "2.1.353", map[string]any{"origin": "inbox"}, [4]bool{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			quietSkills(t)
			t.Setenv(claudeVersion, c.version)
			n := startNode(t, nil)
			n.configure()
			talk := n.talk(c.launcher, startAssistantDir())
			talk.says("hello", c.more)
			n.until("what is offered", func() bool { return n.row(talk.id).Capabilities != nil })
			if got := may(n.row(talk.id)); got != c.want {
				t.Fatalf("offers %v, want %v", got, c.want)
			}
		})
	}
	t.Run("no process", func(t *testing.T) {
		r := newRewound(t, threeQuestions("2.1.353"), nil)
		r.must("node.configure", map[string]any{"keep_sessions": []string{resting}})
		r.until("the conversation to be listed", func() bool { return r.row(resting).Status == proto.StatusOffline })
		row := r.row(resting)
		if got := may(row); !row.Capabilities.Send || got != [4]bool{true, false, true, true} {
			t.Fatalf("offers %v, send %v", got, row.Capabilities.Send)
		}
	})
}

// What a rewind left behind can be read: each point the conversation went on from in two ways, and what was there.
func TestRewindBranches(t *testing.T) {
	r := newRewound(t, threeQuestions(rewinds).user("u2_new", "a1", "revised second question").reply("a2_new", "u2_new"), nil)
	var branches struct {
		Branches []proto.BranchPoint `json:"branches"`
	}
	got := r.ask("session.branches", resting, nil)
	if json.Unmarshal([]byte(got.result), &branches) != nil || len(branches.Branches) != 1 || branches.Branches[0].RootUUID != "u2" || branches.Branches[0].SupersededUUID != "u2_new" {
		t.Fatalf("session.branches: %+v", got)
	}
	got = r.ask("session.branch_subtree", resting, map[string]any{"root_uuid": "u2"})
	var subtree struct {
		Items []proto.Item `json:"items"`
	}
	if json.Unmarshal([]byte(got.result), &subtree) != nil || len(subtree.Items) == 0 || !strings.HasPrefix(subtree.Items[0].ID, "u2#") {
		t.Fatalf("session.branch_subtree: %+v", got)
	}
}

// The plugin that runs a conversation goes back in it: it is told that the conversation is the assistant's, and what the
// manager expects. The context is told again with the next message. It is not asked while the conversation works,
// waits, or compacts, and is asked about one its list calls offline.
func TestRewindPlugin(t *testing.T) {
	n := newCompactsWith(t, map[string]bool{"rewind": true})
	n.answer(func(method string, _ json.RawMessage) (any, error) {
		if method == "session.rewind" {
			return map[string]any{"prompt": "edited prompt", "restore": "conversation", "code_restored": false, "input_cleared": true, "history": "new-hist"}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	n.tells("First message")
	n.shows(proto.StatusWorking, 2, "")
	n.shows(proto.StatusDone, 3, "")
	n.tells("The context is known")
	snapshots := func() int {
		sends := n.agy.asked(send)
		return strings.Count(sends[len(sends)-1], "Example snapshot")
	}
	if snapshots() != 0 {
		t.Fatal("the context was told twice")
	}
	n.shows(proto.StatusIdle, 4, "")
	edit := map[string]any{"target_item_id": "2#0", "expected_history": "h1", "reason": "edit"}
	if got := wentBack(t, n.rewinds(n.id, edit)); got.Prompt != "edited prompt" || got.History != "new-hist" {
		t.Fatalf("went back as %+v", got)
	}
	var asked map[string]any
	if calls := n.agy.asked("session.rewind"); len(calls) != 1 || json.Unmarshal([]byte(calls[0]), &asked) != nil ||
		asked["assistant"] != true || asked["target_item_id"] != "2#0" || asked["expected_history"] != "h1" || asked["reason"] != "edit" {
		t.Fatalf("the plugin was asked %s", calls)
	}
	n.tells("After it")
	if snapshots() != 1 {
		t.Fatal("the context was not told again")
	}
	n.shows(proto.StatusOffline, 5, "")
	wentBack(t, n.rewinds(n.id, edit))
	for i, status := range []string{proto.StatusWorking, proto.StatusBlocked} {
		n.shows(status, int64(6+i), "")
		refusedWith(t, n.rewinds(n.id, edit), "rewind_busy")
	}
	n.shows(proto.StatusDone, 8, "")
	read(t, n.ask(compactAssistant, n.id, nil), delivered)
	refusedWith(t, n.rewinds(n.id, edit), "rewind_busy")
	if got := len(n.agy.asked("session.rewind")); got != 2 {
		t.Fatalf("the plugin was asked %d times", got)
	}
	n.agy.tell("session.compaction.settled", map[string]any{"session_id": n.id})
	n.untilCompaction(proto.CompactionDone, "")
	n.shows(proto.StatusDone, 9, "")
	wentBack(t, n.rewinds(n.id, edit))
}

// A conversation that compacts is not gone back in, also when the list does not show that it compacts and when nobody
// waits for it any more. Afterwards it is.
func TestRewindPluginCompacting(t *testing.T) {
	back := map[string]any{"prompt": "hello", "occurrence": 1}
	refusedUntilSettled := func(t *testing.T, s *silent) {
		t.Helper()
		refusedWith(t, s.rewinds(s.id, back), "rewind_busy")
		if got := s.agy.asked("session.rewind"); len(got) != 0 {
			t.Fatalf("the plugin was asked %s", got)
		}
		s.agy.tell("session.compaction.settled", map[string]any{"session_id": s.id})
		s.until("the rewind", func() bool { return s.rewinds(s.id, back).result != "" })
		if got := len(s.agy.asked("session.rewind")); got != 1 {
			t.Fatalf("the plugin was asked %d times", got)
		}
	}
	can := &proto.SessionCapabilities{Send: true, Rewind: new(true), IdleCompactIfFull: true}
	t.Run("an assistant conversation at a turn's end", func(t *testing.T) {
		s := newSilent(t)
		s.restart(func(saved map[string]any) {
			s.dir = startAssistantDir()
			saved[s.id] = map[string]any{"launcher": "agy", "cwd": s.dir, "runtime_assistant": true}
		})
		s.configure()
		policy := silentPolicy
		policy.AssistantIdleMinutes, policy.AssistantContextTokens, policy.MainCompactWindow = 30, 300_000, 200_000
		s.follows(policy)
		s.joins()
		s.shows(proto.Session{Status: proto.StatusWorking, Rev: 1, ContextTokens: 150_000, UpdatedAt: time.Now().UTC(), Capabilities: can})
		s.shows(proto.Session{Status: proto.StatusDone, Rev: 2, ContextTokens: 250_000, UpdatedAt: time.Now().UTC(), Capabilities: can})
		s.until("/compact", func() bool { return s.compactions() == 1 })
		refusedUntilSettled(t, s)
	})
	for name, more := range map[string]map[string]any{"a task before a message": nil, "a task as the message asked": ifFull(nil)} {
		t.Run(name, func(t *testing.T) {
			s := newSilentOn(t, builtins(t))
			row := proto.Session{Status: proto.StatusDone, Rev: 1, ContextTokens: 950_000, UpdatedAt: s.rests, Capabilities: can}
			s.shows(row)
			params := map[string]any{"text": "the next step", "client_msg_id": "asks-1"}
			maps.Copy(params, more)
			go s.ask("session.send", s.id, params)
			s.until("/compact", func() bool { return s.compactions() == 1 })
			s.reconnect(asSaved) // the message is given up with the connection, the compaction goes on
			s.configure()
			refusedUntilSettled(t, s)
		})
	}
}

// The list offers a plugin's session what the plugin can do, except where the node would refuse it: an Inbox
// conversation, a guest's, a retired segment, an archived one. The code is never restored in the assistant's.
func TestRewindPluginOffered(t *testing.T) {
	id := func(n string) string { return "agy-11111111-1111-4111-8111-1111111111" + n }
	kinds := []struct {
		id        string
		state     map[string]any
		assistant bool
		archived  bool
		want      [4]bool
	}{
		{id("01"), nil, true, false, [4]bool{true, false, true, false}},
		{id("02"), map[string]any{"origin": "inbox"}, true, false, [4]bool{}},
		{id("03"), map[string]any{"guest_kind": "guest"}, true, false, [4]bool{}},
		{id("04"), map[string]any{"segment_retired": true}, true, false, [4]bool{}},
		{id("05"), nil, true, true, [4]bool{}},
		{id("06"), nil, false, false, [4]bool{true, true, true, false}},
		{id("07"), map[string]any{"guest_kind": "guest"}, false, false, [4]bool{}},
	}
	saved := map[string]any{}
	dirs := map[bool]string{}
	n := startNodeWithPrep(t, nil, saved, func(data string) {
		dirs[true], dirs[false] = data+"/assistant", data+"/../work"
		for _, k := range kinds {
			state := map[string]any{"launcher": "agy", "cwd": dirs[k.assistant]}
			if k.assistant {
				state["runtime_assistant"] = true
			}
			for key, v := range k.state {
				state[key] = v
			}
			saved[k.id] = state
		}
	})
	n.configure()
	agy := n.connect(plugin{id: "agy", caps: map[string]bool{"driver_spi": false, "assistant": true, "start": true, "send": true, "rewind": true}})
	rows := make([]map[string]any, 0, len(kinds))
	for _, k := range kinds {
		rows = append(rows, map[string]any{"session_id": k.id, "agent": "agy", "launcher": "agy", "cwd": dirs[k.assistant], "status": proto.StatusIdle, "archived": k.archived,
			"capabilities": map[string]any{"send": true, "rewind": true, "rewind_code": true}})
	}
	agy.listsRows(rows...)
	for _, k := range kinds {
		if got := may(n.row(k.id)); got != k.want {
			t.Errorf("%s: offers %v, want %v", k.id, got, k.want)
		}
	}
	other := n.connect(plugin{id: "customrt", agent: "custom", caps: map[string]bool{"driver_spi": false, "assistant": true, "send": true}})
	const otherID = "other-11111111-2222-4333-8444-555555555511"
	other.listsRows(map[string]any{"session_id": otherID, "agent": "custom", "cwd": dirs[true], "status": proto.StatusIdle})
	if got := may(n.row(otherID)); got != [4]bool{} {
		t.Errorf("a plugin that cannot: offers %v", got)
	}
	refusedWith(t, n.rewinds(otherID, map[string]any{"prompt": "hi", "occurrence": 1}), "rewind_unsupported")
}
