package sessionops_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

// A conversation is a line of segments: sessions the manager prepares, retires and may restore when it moves the
// conversation to another CLI, model or clear context.
const (
	prepareSegment   = "assistant.segment.prepare"
	retireSegment    = "assistant.segment.retire"
	restoreSegment   = "assistant.segment.restore"
	turnOfSegment    = "assistant.segment.turn"
	interruptSegment = "assistant.segment.interrupt"
	checkSegment     = "assistant.segment.check"
	inputOfSegment   = "assistant.segment.input"
	receiptOfSegment = "assistant.segment.receipt"

	retiredCode = "conversation_retired"
)

var done = reply{result: `{"ok":true}`}

// segment is an assistant conversation in a plugin, idle after its first message.
type segment struct {
	*testNode
	acme *pluginConn
	id   string
	rev  int64

	mu   sync.Mutex
	says func(method string, params json.RawMessage) (any, error)
}

func startSegment(t *testing.T, caps ...string) *segment {
	t.Helper()
	s := &segment{testNode: startNode(t, nil), id: "session-a1"}
	s.configure()
	s.connects(caps...)
	took(t, s.ask("assistant.send", "", map[string]any{"launcher": "acme", "cwd": startAssistantDir(), "text": "hello"}))
	s.shows(proto.StatusIdle)
	return s
}

func (s *segment) connects(caps ...string) {
	s.t.Helper()
	can := map[string]bool{"driver_spi": false, "start": true, "send": true, "interrupt": true, "assistant": true}
	for _, c := range caps {
		can[c] = true
	}
	s.acme = s.connect(plugin{id: "acme", caps: can, answer: func(_ *pluginConn, method string, params json.RawMessage) (any, error) {
		s.mu.Lock()
		says := s.says
		s.mu.Unlock()
		if says != nil {
			return says(method, params)
		}
		if method == "session.start" {
			return map[string]any{"session": map[string]any{"session_id": s.id, "cwd": startAssistantDir(), "status": proto.StatusIdle}}, nil
		}
		return map[string]any{"ok": true}, nil
	}})
}

func (s *segment) answer(says func(method string, params json.RawMessage) (any, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.says = says
}

func (s *segment) shows(status string) {
	s.t.Helper()
	s.rev++
	rev := s.rev
	s.acme.tell("runtime.sessions", map[string]any{"sessions": []proto.Session{{SessionID: s.id, Cwd: startAssistantDir(), Status: status, Rev: rev}}})
	s.until("the conversation to be "+status, func() bool {
		row := s.row(s.id) // the node does not push a list that says nothing new
		return row.Status == status && row.Rev == rev
	})
}

// at is the parameters of a request the manager sends at one epoch of the conversation.
func at(epoch int) map[string]any { return map[string]any{"segment_epoch": epoch} }

func sealed(epoch int) map[string]any {
	return map[string]any{"segment_epoch": epoch, "superseded_at_epoch": epoch}
}

// retired is whether the record of the session says it is.
func (n *testNode) retired(id string) bool {
	n.t.Helper()
	is, _ := n.stored(id)["segment_retired"].(bool)
	return is
}

func (n *testNode) storedEpochs(id string) (retiredAt, atLeast any) {
	n.t.Helper()
	state := n.stored(id)
	return state["retired_at_epoch"], state["min_segment_epoch"]
}

func (n *testNode) prepared(params map[string]any) string {
	n.t.Helper()
	have := n.call(prepareSegment, params)
	var got struct {
		SessionID string `json:"session_id"`
		Prepared  bool   `json:"prepared"`
	}
	if json.Unmarshal([]byte(have.result), &got) != nil || !got.Prepared || got.SessionID == "" {
		n.t.Fatalf("prepare: %+v", have)
	}
	return got.SessionID
}

// Preparing a segment starts its session with the role policy and without a turn, once for one operation. Retiring it
// keeps messages out until it is restored. An operation the node does not know is not taken for one that never ran.
func TestSegmentPreparedRetiredRestored(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	claude := n.installClaude(nil)
	const policy = "the role policy the manager made"
	request := map[string]any{"operation_id": "scoped-operation", "launcher": "claude", "cwd": t.TempDir(), "text": "must not become a turn", "supervision_instructions": policy}
	id := n.prepared(request)
	if again := n.prepared(request); again != id {
		t.Fatalf("the same operation made another session: %s, %s", id, again)
	}
	n.untilStored("the receipt and the role policy to be saved", id, func(state map[string]any) bool {
		return state["segment_operation"] == "scoped-operation" && state["supervision_instructions"] == policy
	})
	n.until("the prepared process", func() bool { return len(claude.all()) > 0 })
	if runs := claude.all(); len(runs) != 1 || len(runs[0].users()) != 0 || len(runs[0].read("must not become a turn")) != 0 {
		t.Fatalf("preparation ran a prompt, in %d processes", len(runs))
	}
	read(t, n.ask(retireSegment, id, nil), done)
	refusedWith(t, n.ask("assistant.send", id, map[string]any{"text": "blocked"}), retiredCode)
	if !n.retired(id) {
		t.Fatal("the retirement was not saved")
	}
	read(t, n.ask(restoreSegment, id, nil), done)
	n.untilStored("the restored segment", id, func(state map[string]any) bool { return state["segment_retired"] != true })
	if have := n.call(receiptOfSegment, map[string]any{"operation_id": "unknown-after-restart"}); !strings.Contains(have.result, `"unknown":true`) {
		t.Fatalf("a missing receipt was treated as safe to retry: %+v", have)
	}
}

// A Codex segment has a receipt only once its thread is on disk, which naming it does.
func TestSegmentPreparedInCodexNeedsItsThreadOnDisk(t *testing.T) {
	for _, c := range []struct {
		name, title, want string
		refused           bool
	}{{"named", "Project notes", "Project notes", false}, {"older manager", "", "Persona", false}, {"write failed", "", "", true}} {
		t.Run(c.name, func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			codex := n.installCodex()
			codex.asks(func(run *cliRun, call codexCall) bool {
				if call.Method == "thread/name/set" && c.refused {
					run.says(map[string]any{"id": call.ID, "error": map[string]any{"code": -32000, "message": "cannot write the thread"}})
					return false
				}
				return true
			})
			have := n.call(prepareSegment, map[string]any{"operation_id": "prepare-codex", "launcher": "codex", "cwd": t.TempDir(), "title": c.title})
			receipt := n.call(receiptOfSegment, map[string]any{"operation_id": "prepare-codex"})
			if c.refused {
				refusedWith(t, have, "missing_generation")
				if !strings.Contains(receipt.result, `"unknown":true`) {
					t.Fatalf("a failed write has a receipt: %+v", receipt)
				}
			} else {
				if !strings.Contains(have.result, codexThread) || !strings.Contains(receipt.result, codexThread) {
					t.Fatalf("prepared %+v, receipt %+v", have, receipt)
				}
				var named struct{ ThreadID, Name string }
				if calls := codex.got("thread/name/set"); len(calls) != 1 || json.Unmarshal([]byte(calls[0]), &named) != nil || named.ThreadID != codexThread || named.Name != c.want {
					t.Fatalf("thread names set: %s", calls)
				}
			}
			if turns := codex.got("turn/start"); len(turns) != 0 {
				t.Fatalf("preparation started a turn: %s", turns)
			}
		})
	}
}

// A segment is not retired from under an approval.
func TestSegmentRetirementWaitsForAnApproval(t *testing.T) {
	n := startSegment(t)
	n.shows(proto.StatusBlocked)
	refusedWith(t, n.ask(retireSegment, n.id, nil), assistantwire.CodeConversationBusy)
	if n.retired(n.id) {
		t.Fatal("a refusal retired the segment")
	}
	n.shows(proto.StatusIdle)
	read(t, n.ask(retireSegment, n.id, nil), done)
}

type segmentTarget struct {
	Engine      string `json:"engine"`
	Registered  bool   `json:"registered"`
	Supervision bool   `json:"supervision_policy"`
	Prepare     bool   `json:"prepare"`
}

func (n *testNode) targetOf(launcher string) segmentTarget {
	n.t.Helper()
	have := n.call(checkSegment, map[string]any{"launcher": launcher})
	var target segmentTarget
	if json.Unmarshal([]byte(have.result), &target) != nil {
		n.t.Fatalf("%s(%s): %+v", checkSegment, launcher, have)
	}
	return target
}

// Kiro's companion runs the assistant (caps.assistant) and names its own agent "kiro": a new conversation, a model change
// and a switch away from one need an execution identity for it, never unknown_engine (0.27 conversation segments).
func TestSegmentCheckNamesThePlugin(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	kiro := n.connect(plugin{id: "kiro", caps: map[string]bool{"start": true, "send": true, "interrupt": true, "assistant": true, "supervision_policy": true}})
	if got, want := n.targetOf("kiro"), (segmentTarget{"kiro|runtime:kiro", true, true, true}); got != want {
		t.Fatalf("the plugin's target %+v, want %+v", got, want)
	}
	if len(kiro.asked("session.start")) != 0 || len(kiro.asked(send)) != 0 {
		t.Fatal("checking an identity started or sent a turn")
	}
}

// A plugin that runs Claude is not the Claude of this computer.
func TestSegmentCheckTellsAPluginFromTheCLI(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	acme := n.connect(plugin{id: "acme", agent: "claude", caps: map[string]bool{"start": true, "send": true, "interrupt": true, "assistant": true}})
	target := n.targetOf("acme")
	if target.Engine != "claude|runtime:acme" || !target.Registered || target.Supervision {
		t.Fatalf("the plugin's target: %+v", target)
	}
	if own := n.targetOf("claude"); strings.Contains(own.Engine, target.Engine) {
		t.Fatalf("the CLI's target is the plugin's: %+v", own)
	}
	if len(acme.asked("session.start")) != 0 || len(acme.asked(send)) != 0 {
		t.Fatal("checking an identity started or sent a turn")
	}
}

func (n *testNode) accepted(id, message string) bool {
	n.t.Helper()
	have := n.call(inputOfSegment, map[string]any{"session_id": id, "client_msg_id": message})
	var got struct {
		Accepted bool `json:"accepted"`
	}
	if json.Unmarshal([]byte(have.result), &got) != nil {
		n.t.Fatalf("%s(%q, %q): %+v", inputOfSegment, id, message, have)
	}
	return got.Accepted
}

// sentAs is the client_msg_id of each message with this text that reached the plugin.
func (c *pluginConn) sentAs(text string) []any {
	var ids []any
	for _, params := range c.asked(send) {
		var p map[string]any
		if json.Unmarshal([]byte(params), &p) == nil && p["text"] == text {
			ids = append(ids, p["client_msg_id"])
		}
	}
	return ids
}

// The ids the manager makes for relayed and scheduled messages are receipts of the segment: each is accepted once, stays
// so after a restart, and is not told to the plugin. A caller's own id is.
func TestSegmentInputReceipts(t *testing.T) {
	n := startSegment(t)
	for _, c := range []struct {
		text, message string
		more          map[string]any
		told          any
	}{
		{"relay-body", "segment-once:relay-1", map[string]any{"once_id": "relay-1"}, nil},
		{"scheduled-body", "segment-input:deadbeef", nil, nil},
		{"caller-body", "caller-msg-1", nil, "caller-msg-1"},
	} {
		params := map[string]any{"text": c.text, "client_msg_id": c.message}
		maps.Copy(params, c.more)
		for range 2 {
			if have := n.ask("assistant.send", n.id, params); have.code != "" {
				t.Fatalf("%s: %+v", c.message, have)
			}
		}
		if !n.accepted(n.id, c.message) {
			t.Fatalf("%s was sent and has no receipt", c.message)
		}
		if got := n.acme.sentAs(c.text); len(got) != 1 || got[0] != c.told {
			t.Fatalf("%s reached the plugin as %v, want once as %v", c.message, got, c.told)
		}
	}
	n.shows(proto.StatusIdle)
	read(t, n.ask(retireSegment, n.id, nil), done)
	refusedWith(t, n.ask("assistant.send", n.id, map[string]any{"text": "blocked", "client_msg_id": "segment-input:refused"}), retiredCode)
	if n.accepted(n.id, "segment-input:refused") {
		t.Fatal("a refused message has a receipt")
	}
	if n.accepted(n.id, "") || n.accepted("", "caller-msg-1") {
		t.Fatal("a message or a session without an id has a receipt")
	}
	n.restart(func(map[string]any) {})
	n.configure()
	for _, message := range []string{"segment-once:relay-1", "segment-input:deadbeef", "caller-msg-1"} {
		if !n.accepted(n.id, message) {
			t.Fatalf("the restarted node lost the receipt of %s", message)
		}
	}
}

// The same for a message to a session, an assistant's or not: its id is a receipt, and not the mark of an app's message
// in the transcript.
func TestSegmentInputReceiptOfAMessageToASession(t *testing.T) {
	check := func(t *testing.T, n *testNode, c *pluginConn, id string) {
		t.Helper()
		const message = "segment-input:sess1"
		params := map[string]any{"text": "a scheduled message", "client_msg_id": message}
		for range 2 {
			if have := n.ask(send, id, params); have.code != "" {
				t.Fatalf("%+v", have)
			}
		}
		if !n.accepted(id, message) {
			t.Fatal("the message has no receipt")
		}
		if got := c.sentAs("a scheduled message"); len(got) != 1 || got[0] != nil {
			t.Fatalf("the message reached the plugin as %v, want once without an id", got)
		}
		if have := n.ask("session.items", id, map[string]any{"limit": 10}); have.code != "" || strings.Contains(have.result, message) || !strings.Contains(have.result, "a scheduled message") {
			t.Fatalf("the transcript: %+v", have)
		}
	}
	items := map[string]any{"items": []proto.Item{{Seq: 1, Kind: proto.KindText, Role: "user", Text: "a scheduled message"}}}
	t.Run("an assistant conversation", func(t *testing.T) {
		n := startSegment(t)
		n.answer(func(method string, _ json.RawMessage) (any, error) {
			if method == "session.items" {
				return items, nil
			}
			return map[string]any{"ok": true}, nil
		})
		check(t, n.testNode, n.acme, n.id)
	})
	t.Run("another session", func(t *testing.T) {
		n := startNode(t, nil)
		n.configure()
		acme := n.connect(plugin{id: "acme", caps: map[string]bool{"driver_spi": false, "send": true}, answer: func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
			if method == "session.items" {
				return items, nil
			}
			return map[string]any{"ok": true}, nil
		}})
		acme.lists("work-1", proto.StatusIdle, 1)
		check(t, n, acme, "work-1")
	})
}

// A segment keeps its newest receipts only, and joins those the manager saved with those of messages since.
func TestSegmentInputReceiptsAreBounded(t *testing.T) {
	const id = "session-a1"
	saved := map[string]any{}
	s := &segment{testNode: startNodeWithPrep(t, nil, saved, func(data string) {
		saved[id] = map[string]any{"launcher": "acme", "cwd": filepath.Join(data, "assistant"), "runtime_assistant": true,
			"segment_inputs": []string{"segment-input:before-boot"}}
	}), id: id}
	s.configure()
	s.connects()
	s.shows(proto.StatusIdle)
	say := func(message string) {
		t.Helper()
		if have := s.ask("assistant.send", id, map[string]any{"text": message, "client_msg_id": message, "origin_known": true}); have.code != "" {
			t.Fatalf("%s: %+v", message, have)
		}
	}
	say("segment-input:000")
	if !s.accepted(id, "segment-input:before-boot") || !s.accepted(id, "segment-input:000") {
		t.Fatal("a receipt from before the start, or one since, is lost")
	}
	const last = record.SegmentInputReceiptCap + 5
	for i := 1; i <= last; i++ {
		say(fmt.Sprintf("segment-input:%03d", i))
	}
	say(fmt.Sprintf("segment-input:%03d", last)) // a receipt it has already
	if s.accepted(id, "segment-input:000") {
		t.Fatal("the oldest receipt is still there")
	}
	if !s.accepted(id, fmt.Sprintf("segment-input:%03d", last)) {
		t.Fatal("the newest receipt is missing")
	}
	s.untilStored("the bounded receipts to be saved", id, func(state map[string]any) bool {
		kept, _ := state["segment_inputs"].([]any)
		return len(kept) == record.SegmentInputReceiptCap && kept[len(kept)-1] == fmt.Sprintf("segment-input:%03d", last) &&
			!slices.Contains(kept, any("segment-input:000"))
	})
}

// A message the manager relays is no input of the user's: a conversation idle since then stays so.
func TestSegmentInputDoesNotEndIdleness(t *testing.T) {
	const id = "session-a1"
	since := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	saved := map[string]any{}
	s := &segment{testNode: startNodeWithPrep(t, nil, saved, func(data string) {
		saved[id] = map[string]any{"launcher": "acme", "cwd": filepath.Join(data, "assistant"), "runtime_assistant": true, "is_main": true,
			"idle_compaction": map[string]any{"since": since}}
	}), id: id}
	s.configure()
	s.connects()
	s.shows(proto.StatusIdle)
	const notice = "🔔 任务「Build check」做完了\n这是 Persona 的任务通知" // i18n-ignore: a notice as the manager writes it
	for _, more := range []map[string]any{
		{"once_id": "relay-idle-1", "client_msg_id": "segment-once:relay-idle-1"},
		{"client_msg_id": "segment-input:idle-2"},
	} {
		more["text"], more["origin_known"] = notice, true
		if have := s.ask("assistant.send", id, more); have.code != "" {
			t.Fatalf("%v: %+v", more["client_msg_id"], have)
		}
		s.untilStored("the receipt to be saved", id, func(state map[string]any) bool {
			kept, _ := state["segment_inputs"].([]any)
			return slices.Contains(kept, more["client_msg_id"])
		})
		idle, _ := s.stored(id)["idle_compaction"].(map[string]any)
		if got, err := time.Parse(time.RFC3339, fmt.Sprint(idle["since"])); err != nil || !got.Equal(since) {
			t.Fatalf("%v moved the idle time from %v to %v", more["client_msg_id"], since, idle["since"])
		}
	}
}

// A manager paused past its execution lease (a GC pause, a late packet) sends restore and send for an epoch an
// activation already left. The segment's monotonic fence refuses both with conversation_retired, nothing delivered,
// while a legitimate rollback at the retirement's own epoch, a newer epoch and an older manager (no epoch) still pass
// (#18578).
func TestSegmentEpochFence(t *testing.T) {
	n := startSegment(t)
	// The switch protocol retires the source at epoch 4, then rolls back: the restore at 4 is legitimate.
	read(t, n.ask(retireSegment, n.id, at(4)), done)
	if retiredAt, _ := n.storedEpochs(n.id); !n.retired(n.id) || retiredAt != 4.0 {
		t.Fatalf("the retirement did not save its epoch: %v", retiredAt)
	}
	refusedWith(t, n.ask(restoreSegment, n.id, at(3)), retiredCode)
	read(t, n.ask(restoreSegment, n.id, at(4)), done)

	// The next switch retires it again and activates epoch 5: the activation seals the source.
	read(t, n.ask(retireSegment, n.id, at(4)), done)
	read(t, n.ask(retireSegment, n.id, sealed(5)), done)
	if _, atLeast := n.storedEpochs(n.id); !n.retired(n.id) || atLeast != 5.0 {
		t.Fatalf("the seal did not move the fence: %v", atLeast)
	}

	// The paused manager wakes and sends restore + send at epoch 4: both refused, nothing delivered.
	refusedWith(t, n.ask(restoreSegment, n.id, at(4)), retiredCode)
	if !n.retired(n.id) {
		t.Fatal("the late restore lifted the retirement")
	}
	late := at(4)
	late["text"], late["client_msg_id"] = "late", "late-1"
	refusedWith(t, n.ask("assistant.send", n.id, late), retiredCode)
	if got := n.acme.sentAs("late"); len(got) != 0 {
		t.Fatalf("the late message reached the plugin: %v", got)
	}

	// The fence survives a restart.
	n.restart(func(map[string]any) {})
	n.configure()
	n.connects()
	n.shows(proto.StatusIdle)
	refusedWith(t, n.ask(restoreSegment, n.id, at(4)), retiredCode)

	// A manager from before names no epoch: the fence never refuses it (the retirement mark still decides).
	read(t, n.ask(restoreSegment, n.id, nil), done)
	// A later epoch (the conversation came back to this segment) passes.
	read(t, n.ask(retireSegment, n.id, at(6)), done)
	read(t, n.ask(restoreSegment, n.id, at(7)), done)
}

// holdsSend has the plugin keep the message with this text until the test lets it go, and says once it is there.
func (s *segment) holdsSend(text string) (there <-chan struct{}, letGo func()) {
	arrived, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s.answer(func(method string, params json.RawMessage) (any, error) {
		if method == send && strings.Contains(string(params), `"text":"`+text+`"`) {
			once.Do(func() { close(arrived) })
			<-release
		}
		return map[string]any{"queued": true}, nil
	})
	letGo = sync.OnceFunc(func() { close(release) })
	s.t.Cleanup(letGo)
	return arrived, letGo
}

func (s *segment) sends(text, message string, epoch int) <-chan reply {
	have := make(chan reply, 1)
	params := at(epoch)
	params["text"], params["client_msg_id"], params["origin_known"] = text, message, true
	go func() { have <- s.ask(send, s.id, params) }()
	return have
}

func awaited[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(patience):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// Restoring a segment that is not retired does nothing, and so neither waits for the message under way nor refuses; the
// next message queues behind that one. It still refuses an epoch before the retirement it had.
func TestSegmentRestoreOfAnActiveSegment(t *testing.T) {
	n := startSegment(t)
	read(t, n.ask(retireSegment, n.id, at(2)), done)
	read(t, n.ask(restoreSegment, n.id, at(2)), done)
	there, letGo := n.holdsSend("first")
	first := n.sends("first", "active-send-1", 2)
	awaited(t, "the first message", there)

	saves := len(n.events("state.put"))
	restores := make(chan reply, 4)
	for range cap(restores) {
		go func() { restores <- n.ask(restoreSegment, n.id, at(2)) }()
	}
	for range cap(restores) {
		read(t, awaited(t, "a restore", restores), done)
	}
	refusedWith(t, n.ask(restoreSegment, n.id, at(1)), retiredCode)
	for _, put := range n.events("state.put")[saves:] {
		if strings.Contains(put, n.id) {
			t.Fatalf("restoring an active segment saved %s", put)
		}
	}
	second := n.sends("second", "active-send-2", 2)
	select {
	case have := <-second:
		t.Fatalf("the second message did not wait for the first: %+v", have)
	case <-time.After(noCallWindow):
	}
	letGo()
	for _, have := range []reply{awaited(t, "the first message's reply", first), awaited(t, "the second message's reply", second)} {
		if have.code != "" {
			t.Fatalf("a message was refused: %+v", have)
		}
	}
	var texts []string
	for _, params := range n.acme.asked(send)[1:] {
		var p struct{ Text string }
		_ = json.Unmarshal([]byte(params), &p)
		texts = append(texts, p.Text)
	}
	if !slices.Equal(texts, []string{"first", "second"}) {
		t.Fatalf("the plugin got %v, want [first second]", texts)
	}
}

// codexSegment is an assistant conversation on the fake Codex whose first turn runs.
type codexSegment struct {
	*testNode
	codex *codexCLI
	id    string
}

func startCodexSegment(t *testing.T) *codexSegment { return startCodexSegmentWith(t, nil) }

func startCodexSegmentWith(t *testing.T, more map[string]any) *codexSegment {
	t.Helper()
	n := startNode(t, nil)
	n.configure()
	s := &codexSegment{testNode: n, codex: n.installCodex()}
	s.id = n.startCodex(s.codex, more)
	n.untilRow("the first turn", s.id, func(row proto.Session) bool { return row.Status == proto.StatusWorking })
	return s
}

func (s *codexSegment) runs(commands ...string) {
	data := []map[string]string{}
	for _, c := range commands {
		data = append(data, map[string]string{"command": c})
	}
	s.codex.finds("thread/backgroundTerminals/list", map[string]any{"data": data})
}

// waitsOnCards tells the node the sessions with a card the user has not answered.
func (n *testNode) waitsOnCards(ids ...string) {
	n.t.Helper()
	n.must("node.configure", map[string]any{"pending_interaction_sessions": append([]string{}, ids...)})
}

type segmentTurn struct {
	Status    string    `json:"status"`
	TurnID    string    `json:"turn_id"`
	Reason    string    `json:"reason"`
	Delivered string    `json:"delivered"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (n *testNode) turnOf(id string) segmentTurn {
	n.t.Helper()
	have := n.ask(turnOfSegment, id, nil)
	var turn segmentTurn
	if json.Unmarshal([]byte(have.result), &turn) != nil {
		n.t.Fatalf("%s(%s): %+v", turnOfSegment, id, have)
	}
	return turn
}

// The manager may stop the one turn the user confirmed. Anything that changed since, or that a stop would lose, refuses
// it and says how things stand.
func TestSegmentInterrupt(t *testing.T) {
	for _, c := range []struct{ name, code string }{
		{"expired", "segment_confirmation_expired"},
		{"changed", "segment_turn_changed"},
		{"manager question", "segment_interaction_pending"},
		{"approval", "segment_interaction_pending"},
		{"background work", "segment_background_work"},
		{"unverified background", "segment_background_work"},
		{"concurrent send", assistantwire.CodeConversationBusy},
		{"confirmed turn", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var more map[string]any
			if c.name == "approval" {
				more = map[string]any{"permission_mode": proto.ModeDefault, "permission_mode_explicit": true}
			}
			n := startCodexSegmentWith(t, more)
			turn := n.turnOf(n.id)
			if turn.Status != proto.StatusWorking || turn.TurnID != "turn-1" || !turn.ExpiresAt.After(time.Now()) {
				t.Fatalf("the current turn: %+v", turn)
			}
			request := map[string]any{"expected_turn_id": turn.TurnID, "expires_at": turn.ExpiresAt}
			now := "turn-1"
			switch c.name {
			case "expired":
				request["expires_at"] = time.Now().Add(-time.Second)
			case "changed":
				now = "turn-2"
				n.codex.tells("turn/started", map[string]any{"turn": map[string]string{"id": now}})
				n.until("the next turn", func() bool { return n.turnOf(n.id).TurnID == now })
			case "manager question":
				n.waitsOnCards(n.id)
			case "approval":
				asked, letGo := n.holdsCards()
				defer letGo()
				n.codex.requests(7, "item/commandExecution/requestApproval", map[string]any{"turnId": now, "itemId": "cmd", "command": "touch notes.txt", "cwd": startAssistantDir()})
				awaited(t, "the approval's card", asked)
			case "background work":
				n.runs("watch a build")
			case "unverified background":
				n.codex.finds("thread/backgroundTerminals/list", map[string]any{})
			case "concurrent send":
				held, letGo := n.codex.holds("turn/steer")
				defer letGo()
				go func() { n.ask(send, n.id, map[string]any{"text": "and then", "client_msg_id": "m-2"}) }()
				awaited(t, "the message under way", held)
			}
			if c.code == "" {
				n.codex.asks(func(run *cliRun, call codexCall) bool {
					if call.Method == "turn/interrupt" {
						run.says(map[string]any{"id": call.ID, "result": map[string]any{}})
						n.codex.ends(now, "interrupted")
						return false
					}
					return true
				})
				if have := n.ask(interruptSegment, n.id, request); !strings.Contains(have.result, `"settled":true`) {
					t.Fatalf("interrupt: %+v", have)
				}
				want := `{"threadId":"` + codexThread + `","turnId":"turn-1"}`
				if calls := n.codex.got("turn/interrupt"); !slices.Equal(calls, []string{want}) {
					t.Fatalf("Codex was interrupted with %s, want %s", calls, want)
				}
				read(t, n.ask(retireSegment, n.id, nil), done)
			} else {
				have := n.ask(interruptSegment, n.id, request)
				refusedWith(t, have, c.code)
				var stands segmentTurn
				if json.Unmarshal([]byte(have.data), &stands) != nil || stands.Status == "" || stands.Delivered != "none" || stands.TurnID != now {
					t.Fatalf("the refusal says %s, want how %s stands", have.data, now)
				}
				if calls := n.codex.got("turn/interrupt"); len(calls) != 0 {
					t.Fatalf("a refusal interrupted a turn: %s", calls)
				}
			}
			if calls := n.codex.got("thread/backgroundTerminals/clean"); len(calls) != 0 {
				t.Fatal("it did the cleanup of a user's stop")
			}
			if cause := n.stored(n.id)["stop_cause"]; cause != nil && cause != "" {
				t.Fatalf("it saved a user's stop: %v", cause)
			}
		})
	}
}

// holdsCards leaves the cards the node asks for unanswered until the test lets go, and says once there is one.
func (n *testNode) holdsCards() (asked <-chan struct{}, letGo func()) {
	there, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	n.mu.Lock()
	before := n.answers
	n.answers = func(method string, params json.RawMessage) (any, bool) {
		if method == "interaction.create" {
			once.Do(func() { close(there) })
			<-release
			return proto.Resolution{Dismiss: true}, true
		}
		if before != nil {
			return before(method, params)
		}
		return nil, false
	}
	n.mu.Unlock()
	letGo = sync.OnceFunc(func() { close(release) })
	n.t.Cleanup(letGo)
	return there, letGo
}

// holds keeps the next request of this method unanswered until the test lets go, and says once it came.
func (c *codexCLI) holds(method string) (came <-chan struct{}, letGo func()) {
	there, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	c.asks(func(_ *cliRun, call codexCall) bool {
		if call.Method == method {
			once.Do(func() { close(there) })
			<-release
		}
		return true
	})
	letGo = sync.OnceFunc(func() { close(release) })
	c.t.Cleanup(letGo)
	return there, letGo
}

func TestSegmentInterruptWithoutAProvenTurn(t *testing.T) {
	const id = "0a0b0c0d-0000-4000-8000-000000000001"
	n := startNodeWith(t, nil, map[string]any{id: map[string]any{"launcher": "claude"}})
	n.configure()
	refusedWith(t, n.ask(interruptSegment, id, map[string]any{"expected_turn_id": "unproven", "expires_at": time.Now().Add(time.Second)}), "segment_turn_unverified")
}

// What the user confirmed is looked at again once Codex answered what runs.
func TestSegmentInterruptLooksAgainAfterAsking(t *testing.T) {
	for _, c := range []struct{ name, code string }{{"new turn", "segment_turn_changed"}, {"new approval", "segment_interaction_pending"}} {
		t.Run(c.name, func(t *testing.T) {
			n := startCodexSegment(t)
			n.codex.asks(func(run *cliRun, call codexCall) bool {
				if call.Method != "thread/read" {
					return true
				}
				if c.name == "new turn" {
					n.codex.tells("turn/started", map[string]any{"turn": map[string]string{"id": "turn-2"}})
				} else {
					n.waitsOnCards(n.id)
				}
				return true
			})
			refusedWith(t, n.ask(interruptSegment, n.id, map[string]any{"expected_turn_id": "turn-1", "expires_at": time.Now().Add(time.Minute)}), c.code)
			if calls := n.codex.got("turn/interrupt"); len(calls) != 0 {
				t.Fatalf("changed while it asked, and interrupted: %s", calls)
			}
		})
	}
}

// leavesAStaleTask ends the turn with a background task still running, which then ends without a word.
func (s *codexSegment) leavesAStaleTask() {
	s.t.Helper()
	s.runs("finished background task")
	s.codex.ends("turn-1", "completed")
	s.untilRow("the task the turn left", s.id, func(row proto.Session) bool { return len(row.Background) == 1 })
	s.runs()
}

// A card that comes while the node asks what still runs keeps the segment.
func TestSegmentRetirementLooksAgainAfterAsking(t *testing.T) {
	n := startCodexSegment(t)
	n.leavesAStaleTask()
	n.codex.asks(func(_ *cliRun, call codexCall) bool {
		if call.Method == "thread/backgroundTerminals/list" {
			n.waitsOnCards(n.id)
		}
		return true
	})
	refusedWith(t, n.ask(retireSegment, n.id, at(1)), assistantwire.CodeConversationBusy)
	if n.retired(n.id) {
		t.Fatal("the segment was retired while a card was pending")
	}
	n.codex.asks(nil)
	n.waitsOnCards()
	read(t, n.ask(retireSegment, n.id, at(1)), done)
}

// While a retirement asks Codex what runs, neither a restore nor another retirement gets between; the seal of a newer
// epoch does, and the retirement it overtook is refused.
func TestSegmentRetirementUnderWay(t *testing.T) {
	begin := func(t *testing.T) (*codexSegment, <-chan reply, func()) {
		t.Helper()
		n := startCodexSegment(t)
		n.leavesAStaleTask()
		asking, letGo := n.codex.holds("thread/backgroundTerminals/list")
		retires := make(chan reply, 1)
		go func() { retires <- n.ask(retireSegment, n.id, at(4)) }()
		awaited(t, "the retirement to ask what runs", asking)
		if n.retired(n.id) {
			t.Fatal("the segment is retired before the answer")
		}
		return n, retires, letGo
	}
	t.Run("restored or retired meanwhile", func(t *testing.T) {
		n, retires, letGo := begin(t)
		refusedWith(t, n.ask(restoreSegment, n.id, at(4)), assistantwire.CodeConversationBusy)
		refusedWith(t, n.ask(retireSegment, n.id, at(4)), assistantwire.CodeConversationBusy)
		letGo()
		read(t, awaited(t, "the retirement", retires), done)
		if retiredAt, _ := n.storedEpochs(n.id); !n.retired(n.id) || retiredAt != 4.0 {
			t.Fatalf("after the retirement: %v", n.stored(n.id))
		}
		read(t, n.ask(restoreSegment, n.id, at(4)), done)
		n.untilStored("the restored segment", n.id, func(state map[string]any) bool { return state["segment_retired"] != true })
	})
	t.Run("sealed meanwhile", func(t *testing.T) {
		n, retires, letGo := begin(t)
		read(t, n.ask(retireSegment, n.id, sealed(5)), done)
		if _, atLeast := n.storedEpochs(n.id); !n.retired(n.id) || atLeast != 5.0 {
			t.Fatalf("after the seal: %v", n.stored(n.id))
		}
		letGo()
		refusedWith(t, awaited(t, "the overtaken retirement", retires), retiredCode)
		if _, atLeast := n.storedEpochs(n.id); !n.retired(n.id) || atLeast != 5.0 {
			t.Fatalf("at the end: %v", n.stored(n.id))
		}
	})
}

// clearing prepares a segment for a cleared conversation, with the policy, model and mode of the one before.
func clearing(launcher, dir, model string) map[string]any {
	return map[string]any{
		"operation_id": "clear-operation", "session_id": "older-physical-segment", "launcher": launcher,
		"cwd": dir, "model": model, "permission_mode": "plan", "permission_mode_explicit": true,
		"supervision_instructions": "Follow this direction's policy.", "text": "This is old context.",
	}
}

func (n *testNode) firstInput(id string, resumeOnly bool) reply {
	return n.ask("assistant.send", id, map[string]any{
		"resume_only": resumeOnly, "text": "First real input.",
		"supervision_instructions": "Follow this direction's policy.", "segment_epoch": 2,
	})
}

// A cleared conversation starts with the model, mode and policy it had, and none of its words, also when the node
// restarted before the first message.
func TestSegmentPreparedForAClear(t *testing.T) {
	t.Run("Claude", func(t *testing.T) {
		n := startNode(t, nil)
		n.configure()
		claude := n.installClaude(nil)
		id := n.prepared(clearing("claude", t.TempDir(), "sonnet"))
		first := claude.last()
		if first.flag("--session-id") != id || first.flag("--model") != "sonnet" || !strings.Contains(strings.Join(first.Args, " "), "Follow this direction's policy.") {
			t.Fatalf("the prepared process lacks the id, the model or the policy: %q", first.Args)
		}
		if len(first.read(`"mode":"plan"`)) == 0 || len(first.users()) != 0 {
			t.Fatal("the prepared process is not in plan mode, or was given a message")
		}
		n.restart(func(map[string]any) {})
		n.configure()
		if out := startAssistantReplyOf(t, n.firstInput(id, true)); out.SessionID != id {
			t.Fatalf("the first message went to %s, want %s", out.SessionID, id)
		}
		n.until("the first message", func() bool { return len(claude.last().users()) == 1 })
		if said := claude.last().users()[0]; claude.last() == first || !strings.Contains(said, "First real input.") || strings.Contains(said, "This is old context.") {
			t.Fatalf("the first message: %s", said)
		}
	})
	for _, gone := range []bool{false, true} {
		t.Run(map[bool]string{false: "Codex", true: "Codex, its thread lost"}[gone], func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			codex := n.installCodex()
			dir := t.TempDir()
			path := writeRollout(t, n.codexHome, codexThread, dir)
			thread := threadAt(path)
			codex.finds("thread/start", thread)
			codex.finds("thread/resume", thread)
			id := n.prepared(clearing("codex", dir, "gpt-5"))
			starts := codex.got("thread/start")
			if len(starts) != 1 || !strings.Contains(starts[0], `"model":"gpt-5"`) || !strings.Contains(starts[0], `"sandbox":"read-only"`) || !strings.Contains(starts[0], "Follow this direction's policy.") {
				t.Fatalf("the prepared thread's options: %s", starts)
			}
			if turns := codex.got("turn/start"); len(turns) != 0 {
				t.Fatalf("preparation sent a message: %s", turns)
			}
			n.restart(func(map[string]any) {})
			n.configure()
			if gone {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			have := n.firstInput(id, false)
			turns := codex.got("turn/start")
			if gone {
				refusedWith(t, have, "missing_generation")
				if len(turns) != 0 {
					t.Fatalf("a lost thread got a message: %s", turns)
				}
			} else if out := startAssistantReplyOf(t, have); out.SessionID != id || len(turns) != 1 || !strings.Contains(turns[0], "First real input.") || strings.Contains(turns[0], "This is old context.") {
				t.Fatalf("the first message to %s: %s", out.SessionID, turns)
			}
			if starts := codex.got("thread/start"); len(starts) != 1 {
				t.Fatalf("the first message made another thread: %s", starts)
			}
		})
	}
	t.Run("Antigravity", func(t *testing.T) {
		n := startNode(t, nil)
		n.configure()
		row := proto.Session{SessionID: "agy-01a19300-7e92-7073-9bb8-d2ad3126f328", Cwd: t.TempDir(), Status: proto.StatusIdle, PermissionMode: "plan"}
		p := plugin{id: "agy", caps: map[string]bool{"driver_spi": false, "start": true, "send": true, "interrupt": true, "assistant": true, "supervision_policy": true},
			answer: func(_ *pluginConn, method string, _ json.RawMessage) (any, error) {
				if method == "session.start" {
					return map[string]any{"session": row}, nil
				}
				return map[string]bool{"ok": true}, nil
			}}
		agy := n.connect(p)
		id := n.prepared(clearing("agy", row.Cwd, "gemini-test"))
		starts := agy.asked("session.start")
		if id != row.SessionID || len(starts) != 1 || len(agy.asked(send)) != 0 {
			t.Fatalf("the plugin did not start one empty segment: %s, %s", id, starts)
		}
		for _, want := range []string{`"model":"gemini-test"`, `"permission_mode":"plan"`, "Follow this direction's policy."} {
			if !strings.Contains(starts[0], want) || strings.Contains(starts[0], "This is old context.") {
				t.Fatalf("the start lacks %s or has the old words: %s", want, starts[0])
			}
		}
		n.restart(func(map[string]any) {})
		n.configure()
		again := n.connect(p)
		again.tell("runtime.sessions", map[string]any{"sessions": []proto.Session{row}})
		n.untilRow("the segment after the restart", id, func(s proto.Session) bool { return s.SessionID == id })
		if out := startAssistantReplyOf(t, n.firstInput(id, true)); out.SessionID != id {
			t.Fatalf("the first message went to %s, want %s", out.SessionID, id)
		}
		sends := again.asked(send)
		if len(sends) != 1 || len(again.asked("session.start")) != 0 {
			t.Fatalf("the plugin got %d messages and %d starts, want one message", len(sends), len(again.asked("session.start")))
		}
		if !strings.Contains(sends[0], "First real input.") || !strings.Contains(sends[0], "Follow this direction's policy.") || strings.Contains(sends[0], "This is old context.") {
			t.Fatalf("the first message: %s", sends[0])
		}
	})
	t.Run("a plugin that takes no policy", func(t *testing.T) {
		n := startNode(t, nil)
		n.configure()
		acme := n.connect(plugin{id: "acme", caps: map[string]bool{"start": true, "send": true, "interrupt": true, "assistant": true}})
		have := n.call(prepareSegment, map[string]any{"operation_id": "clear-operation", "launcher": "acme", "cwd": t.TempDir(), "supervision_instructions": "Direction policy."})
		refusedWith(t, have, assistantwire.CodeSupervisionRuntime)
		if starts := acme.asked("session.start"); len(starts) != 0 {
			t.Fatalf("started without a way to give the policy: %s", starts)
		}
	})
}

// agySegment is an Antigravity conversation as its plugin lists it.
func agySegment(t *testing.T, row proto.Session) *segment {
	t.Helper()
	s := &segment{testNode: startNode(t, nil), id: "agy-" + compactsNative}
	s.configure()
	s.acme = s.connect(plugin{id: "agy", caps: map[string]bool{"driver_spi": false, "start": true, "send": true, "interrupt": true, "assistant": true},
		answer: func(_ *pluginConn, method string, params json.RawMessage) (any, error) {
			s.mu.Lock()
			says := s.says
			s.mu.Unlock()
			if says != nil {
				return says(method, params)
			}
			return map[string]any{"ok": true}, nil
		}})
	row.SessionID, row.Agent, row.Cwd, row.Rev = s.id, "agy", startAssistantDir(), 7
	s.acme.tell("runtime.sessions", map[string]any{"sessions": []proto.Session{row}})
	s.until("the plugin's list", func() bool { return s.row(s.id).Rev == 7 })
	return s
}

// Whether a segment is at rest is only said when it is known: an Antigravity conversation its plugin runs, or a
// conversation of this computer whose process ended. Everything else is not verified, or busy.
func TestSegmentTurnAtRest(t *testing.T) {
	const unverified = "segment_turn_unverified"
	for _, c := range []struct {
		name           string
		row            proto.Session
		status, reason string // "" is any status
	}{
		{"no status", proto.Session{Status: proto.StatusUnknown, Assistant: true}, proto.StatusIdle, ""},
		{"done", proto.Session{Status: proto.StatusDone, Assistant: true}, proto.StatusDone, ""},
		{"working", proto.Session{Status: proto.StatusWorking, Assistant: true}, proto.StatusWorking, unverified},
		{"a message queued", proto.Session{Status: proto.StatusDone, Queued: []string{"pending"}}, "", assistantwire.CodeConversationBusy},
		{"starting", proto.Session{Status: proto.StatusDone, Starting: true}, "", assistantwire.CodeConversationBusy},
		{"background work", proto.Session{Status: proto.StatusDone, Background: []proto.BackgroundTask{{ID: "bg-1"}}}, "", "segment_background_work"},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := agySegment(t, c.row)
			if got := n.turnOf(n.id); c.status != "" && got.Status != c.status || got.Reason != c.reason {
				t.Fatalf("got %+v, want %q and reason %q", got, c.status, c.reason)
			}
		})
	}
	t.Run("a message under way", func(t *testing.T) {
		n := agySegment(t, proto.Session{Status: proto.StatusUnknown, Assistant: true})
		there, _ := n.holdsSend("first")
		n.sends("first", "m-1", 0)
		awaited(t, "the message", there)
		if got := n.turnOf(n.id); got.Status != proto.StatusWorking || got.Reason != unverified {
			t.Fatalf("got %+v, want working and unverified", got)
		}
	})
	t.Run("another plugin without a status", func(t *testing.T) {
		n := startSegment(t)
		n.shows(proto.StatusUnknown)
		if got := n.turnOf(n.id); got.Status != proto.StatusUnknown || got.Reason != unverified {
			t.Fatalf("got %+v, want unknown and unverified", got)
		}
	})
	t.Run("no process", func(t *testing.T) {
		const id, away = "0a0b0c0d-0000-4000-8000-000000000001", "agy-" + compactsNative
		n := startNodeWith(t, nil, map[string]any{id: map[string]any{"launcher": "claude"}, away: map[string]any{"launcher": "agy"}})
		n.configure()
		if got := n.turnOf(id); got.Status != proto.StatusIdle || got.Reason != "" {
			t.Fatalf("an ended conversation: %+v, want idle", got)
		}
		for _, other := range []string{"never-seen-session", away} {
			if got := n.turnOf(other); got.Status != proto.StatusUnknown || got.Reason != unverified {
				t.Fatalf("%s: %+v, want unknown and unverified", other, got)
			}
		}
	})
}

// A message Claude holds in its queue keeps the segment; withdrawn, it does not.
func TestSegmentRetirementWaitsForAQueuedMessage(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	uuid := func(line string) string {
		var m struct{ UUID string }
		_ = json.Unmarshal([]byte(line), &m)
		return m.UUID
	}
	lifecycle := func(run *cliRun, id, state string) {
		run.says(map[string]any{"type": "command_lifecycle", "command_uuid": id, "state": state})
	}
	claude := n.installClaude(func(run *cliRun, _ string) {
		said := run.users()
		if id := uuid(said[len(said)-1]); len(said) == 1 {
			lifecycle(run, id, "started")
		} else {
			lifecycle(run, id, "queued")
		}
	})
	id := startAssistantReplyOf(t, n.call("assistant.send", map[string]any{"launcher": "claude", "cwd": startAssistantDir(), "text": "hello"})).SessionID
	n.until("the first turn", func() bool {
		return n.row(id).Status == proto.StatusWorking && len(claude.all()) == 1 && len(claude.last().users()) == 1
	})
	if have := n.ask("assistant.send", id, map[string]any{"text": "and then", "client_msg_id": "m-2", "origin_known": true}); have.code != "" {
		t.Fatalf("%+v", have)
	}
	n.until("the queued message", func() bool { return len(n.row(id).Queued) == 1 })
	claude.last().answers("ok")
	lifecycle(claude.last(), uuid(claude.last().users()[0]), "completed")
	n.until("the first turn's end", func() bool { return n.row(id).Status != proto.StatusWorking })
	refusedWith(t, n.ask(retireSegment, id, at(1)), assistantwire.CodeConversationBusy)
	if n.retired(id) {
		t.Fatal("a refusal retired the segment")
	}
	said := claude.last().users()
	lifecycle(claude.last(), uuid(said[len(said)-1]), "cancelled")
	n.until("the withdrawn message", func() bool { return len(n.row(id).Queued) == 0 })
	read(t, n.ask(retireSegment, id, at(1)), done)
}

// A thread of another Codex home has a public id of its own; Codex is asked about it by the thread's.
func TestSegmentInterruptInAnotherCodexHome(t *testing.T) {
	const raw = "019a0000-2000-7000-8000-333333333312"
	saved := map[string]any{}
	var home, id string
	n := startNodeWithPrep(t, nil, saved, func(data string) {
		home = filepath.Join(filepath.Dir(data), "codex-work")
		if err := os.MkdirAll(home, 0o700); err != nil {
			t.Fatal(err)
		}
		real, err := filepath.EvalSymlinks(home)
		if err != nil {
			t.Fatal(err)
		}
		home = real
		id = codexhome.SourceID(home, raw, filepath.Join(filepath.Dir(data), ".codex"))
		saved[id] = map[string]any{"launcher": "codex", "cwd": filepath.Join(data, "assistant"), "origin_known": true}
	})
	codex := n.installCodex()
	path := writeRollout(t, home, raw, startAssistantDir())
	n.must("node.configure", map[string]any{"engine": "none", "machine_id": "box", "codex": map[string]any{
		"homes": []string{n.codexHome, home}, "legacy_home": n.codexHome, "discovery": false}})
	n.must("sessions.list", map[string]any{})
	thread := map[string]any{"id": raw, "path": path}
	codex.finds("initialize", map[string]any{"codexHome": home})
	codex.finds("thread/resume", map[string]any{"thread": thread})
	codex.finds("thread/read", map[string]any{"thread": map[string]any{"id": raw, "status": map[string]string{"type": "active"}}})
	if out := startAssistantReplyOf(t, n.ask("assistant.send", id, map[string]any{"text": "hello", "origin_known": true})); out.SessionID != id {
		t.Fatalf("the message went to %s, want %s", out.SessionID, id)
	}
	n.until("the turn", func() bool { return n.turnOf(id).TurnID == "turn-1" })
	turn := n.turnOf(id)
	if turn.Status != proto.StatusWorking || turn.Reason != "" {
		t.Fatalf("got %+v, want a working turn", turn)
	}
	reads := len(codex.got("thread/read"))
	codex.asks(func(run *cliRun, call codexCall) bool {
		if call.Method != "turn/interrupt" {
			return true
		}
		run.says(map[string]any{"id": call.ID, "result": map[string]any{}})
		codex.tells("turn/completed", map[string]any{"threadId": raw, "turn": map[string]any{"id": "turn-1", "status": "interrupted"}})
		return false
	})
	if have := n.ask(interruptSegment, id, map[string]any{"expected_turn_id": turn.TurnID, "expires_at": turn.ExpiresAt}); !strings.Contains(have.result, `"settled":true`) {
		t.Fatalf("interrupt: %+v", have)
	}
	if got, want := codex.got("thread/read")[reads:], `{"includeTurns":false,"threadId":"`+raw+`"}`; !slices.Equal(got, []string{want}) {
		t.Fatalf("Codex was asked about %s, want %s once", got, want)
	}
	if got, want := codex.got("turn/interrupt"), `{"threadId":"`+raw+`","turnId":"turn-1"}`; !slices.Equal(got, []string{want}) {
		t.Fatalf("Codex was interrupted with %s, want %s", got, want)
	}
}

// Aliases of the login shell are what they run, also when asking the program failed; one that runs a CLI the assistant
// has no segments for is refused.
func TestSegmentCheckResolvesShellAliases(t *testing.T) {
	n := startNode(t, nil)
	n.installCLI("claude", "exit 1", nil, nil)
	n.installCLI("codex", "exit 1", nil, nil)
	n.installCLI("pi", "exit 1", nil, nil)
	t.Setenv("SHELL", "/bin/bash")
	n.configure()
	listed := n.shellOffers(`export PATH="$HOME/.local/bin:/usr/bin:/bin"
alias shell-claude-wrap='claude --model sonnet'
alias shell-codex-wrap='codex --profile work'
alias shell-pi-wrap='pi --fast'
`)
	for _, alias := range []string{"shell-claude-wrap", "shell-codex-wrap"} {
		if !strings.Contains(listed.result, `"`+alias+`"`) {
			t.Fatalf("%s is not listed: %+v", alias, listed)
		}
	}
	for launcher, engine := range map[string]string{"shell-claude-wrap": "claude", "shell-codex-wrap": "codex"} {
		if got, want := n.targetOf(launcher), (segmentTarget{engine, true, true, true}); got != want {
			t.Fatalf("%s: %+v, want %+v", launcher, got, want)
		}
	}
	refusedWith(t, n.call(checkSegment, map[string]any{"launcher": "shell-pi-wrap"}), "unknown_engine")
}

// While a compaction or an interrupt of the retired session is under way, it is not restored.
func TestSegmentRestoreWaitsForWhatIsUnderWay(t *testing.T) {
	for _, c := range []struct {
		method string
		asked  string
	}{{compactAssistant, send}, {interrupt, interrupt}} {
		t.Run(c.method, func(t *testing.T) {
			n := startSegment(t)
			read(t, n.ask(retireSegment, n.id, at(4)), done)
			arrived, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			letGo := sync.OnceFunc(func() { close(release) })
			t.Cleanup(letGo)
			n.answer(func(method string, _ json.RawMessage) (any, error) {
				if method == c.asked {
					once.Do(func() { close(arrived) })
					<-release
				}
				return map[string]any{"ok": true}, nil
			})
			ended := make(chan reply, 1)
			go func() { ended <- n.ask(c.method, n.id, nil) }()
			select {
			case <-arrived:
			case have := <-ended:
				t.Fatalf("%s did not reach the plugin: %+v", c.method, have)
			case <-time.After(patience):
				t.Fatalf("%s did not reach the plugin", c.method)
			}
			refusedWith(t, n.ask(restoreSegment, n.id, at(4)), assistantwire.CodeConversationBusy)
			if !n.retired(n.id) {
				t.Fatal("a refused restore lifted the retirement")
			}
			letGo()
			awaited(t, c.method, ended)
			read(t, n.ask(restoreSegment, n.id, at(4)), done)
			n.untilStored("the restored segment", n.id, func(state map[string]any) bool { return state["segment_retired"] != true })
		})
	}
}
