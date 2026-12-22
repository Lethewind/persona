package platformtest

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const relayText = "Placeholder ID TEST-0001"

func RelayTracks() []db.Track {
	return []db.Track{
		{Slug: "other-plain", Template: "space"},
		{Slug: "confirm", Template: "space", ConfigOverride: []byte(`{"usage":[{"scene":"hand_off","category":"*","rule":"confirm"}]}`)},
		{Slug: "redact", Template: "space", ConfigOverride: []byte(`{"usage":[{"scene":"lock_screen","category":"*","rule":"redact"}]}`)},
		{Slug: "restricted", Template: "space", ConfigOverride: []byte(`{"usage":[{"scene":"elsewhere","category":"*","rule":"minimal"}]}`)},
	}
}

func SetupRelaySessions(set func(string, ...proto.Session), link func(string, string, string, string, string)) {
	set("qa-machine", RelayConversations()...)
	set("box", RelayAgents()...)
	link("box", "child-plain", "qa-machine", "qa-plain-1", proto.SubagentOriginA2A)
	link("box", "child-health", "qa-machine", "qa-health-1", proto.SubagentOriginA2A)
	link("box", "task-child", "qa-machine", "task-parent", proto.SubagentOriginA2A)
}

func RelayConversations() []proto.Session {
	var rows []proto.Session
	add := func(id, space string) {
		rows = append(rows, proto.Session{SessionID: id, MachineID: "qa-machine", Space: space, Assistant: true, Status: proto.StatusIdle})
	}
	for _, id := range []string{"qa-main", "other", "outward", "private", "guest", "noted", "noted-restricted", "noted-plain", "main-segment"} {
		add(id, "")
	}
	for _, id := range []string{"qa-plain-1", "peer", "outward-source", "private-source", "guest-source", "noted-health-source", "noted-plain-source", "noted-restricted-source"} {
		add(id, "qa-plain")
	}
	for _, tc := range relayTaskCases {
		add("sender-"+tc.name, "qa-plain")
		add("recipient-"+tc.name, "")
	}
	add("task-parent", "qa-plain")
	add("qa-health-1", "health")
	add("other_plain", "other-plain")
	for _, space := range []string{"", "qa-plain"} {
		suffix := ""
		if space != "" {
			suffix = "-source"
			add("agent-source", space)
			rows[len(rows)-1].Assistant = false
			add("foreign-source", space)
			rows[len(rows)-1].Manager = "other-manager"
		}
		add("deleted"+suffix, space)
		rows[len(rows)-1].SetDeleted(true)
		add("hidden"+suffix, space)
		rows[len(rows)-1].SetHiddenByDirectory(true)
	}
	for _, slug := range []string{"confirm", "redact", "restricted", "unregistered"} {
		add(slug, slug)
	}
	return append(rows, proto.Session{MachineID: "qa-machine", SessionID: "agent"},
		proto.Session{MachineID: "qa-machine", SessionID: "foreign", Assistant: true, Manager: "other-manager"})
}

func RelayAgents() []proto.Session {
	return []proto.Session{
		{SessionID: "task-child", MachineID: "box", Status: proto.StatusIdle, IsSubagent: true},
		{SessionID: "child-plain", MachineID: "box", Cwd: "/work/research", Status: proto.StatusIdle, IsSubagent: true},
		{SessionID: "child-health", MachineID: "box", Cwd: "/work/health-sub", Status: proto.StatusIdle, IsSubagent: true},
		{SessionID: "stranger-agent", MachineID: "box", Cwd: "/code/app", Status: proto.StatusIdle},
		{SessionID: "qa-main", MachineID: "box", Assistant: true, Status: proto.StatusIdle},
	}
}

func RegisterRelayReaders(t *testing.T, ctx context.Context, guest func(context.Context, string, string, []string) error,
	origin func(context.Context, string, string, string, string, string), outward string) {
	t.Helper()
	for _, id := range []string{"guest", "guest-source"} {
		if err := guest(ctx, "qa-machine", id, []string{"kb_read"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"outward", "outward-source"} {
		origin(ctx, "qa-machine", id, outward, "", "")
	}
}

func RelayNotes() []db.ConversationSpace {
	return []db.ConversationSpace{
		{MachineID: "qa-machine", SessionID: "noted", Space: "health"},
		{MachineID: "qa-machine", SessionID: "noted-restricted", Space: "restricted"},
		{MachineID: "qa-machine", SessionID: "noted-plain", Space: "other-plain"},
		{MachineID: "qa-machine", SessionID: "noted-health-source", Space: "health"},
		{MachineID: "qa-machine", SessionID: "noted-restricted-source", Space: "restricted"},
		{MachineID: "qa-machine", SessionID: "noted-plain-source", Space: "other-plain"},
	}
}

func RelayLogicalIndex() map[[2]string]*db.LogicalConversation {
	return map[[2]string]*db.LogicalConversation{
		{"qa-machine", "qa-main"}: {
			MachineID: "qa-machine", SessionID: "qa-main", Epoch: 2,
			Segments: []logwire.Segment{
				{ID: "first", Ordinal: 1, MachineID: "qa-machine", SessionID: "qa-main", State: "retired"},
				{ID: "second", Ordinal: 2, MachineID: "qa-machine", SessionID: "main-segment", State: "active"},
			},
		},
	}
}

// OutboundChecks exercises the real conversation tool and the gate behind its destination lookup.
// The gate can see a stale destination even when a fresh tool lookup would refuse it earlier.
type OutboundChecks struct {
	Confirm  func(context.Context, string, string, string, string, bool, string, string, string, json.RawMessage) (bool, string, error)
	Mutate   func(context.Context, string, proto.Session, string, string, string, json.RawMessage, string) error
	Send     func(context.Context, string, json.RawMessage) (string, error)
	Await    func() (proto.Interaction, bool)
	Action   func(context.Context, assistantwire.Action) (assistantwire.ActionResult, error)
	Kept     func(target, source, text string) bool
	Main     func(*testing.T, string)
	Pending  func() []proto.Interaction
	TagCalls func() int
}

func (c OutboundChecks) answer(t *testing.T, ctx context.Context, source, tool string, expired bool) {
	t.Helper()
	card, got := c.Await()
	if !got || !card.OwnerProposal || card.ToolName != tool || card.SessionID != source || card.ExpiresAt.Sub(card.CreatedAt) != 15*time.Minute {
		t.Fatalf("expected a 15 minute owner proposal for %s from %s, got %+v", tool, source, card)
	}
	answer := json.RawMessage(`{"allow":false}`)
	if expired {
		answer, _ = json.Marshal(proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired})
	}
	if _, err := c.Action(ctx, assistantwire.Action{Op: "answer", InteractionID: card.ID, Answer: answer}); err != nil {
		t.Fatal(err)
	}
}

func (c OutboundChecks) CheckTagTimeout(t *testing.T, ctx context.Context) {
	t.Helper()
	for i := range 2 {
		ok, outcome, err := c.Confirm(ctx, "qa-machine", "qa-plain-1", "box", "stranger-agent", false,
			"agent_send", "Summarize the findings.", "summary", nil)
		if err != nil || !ok || outcome != "" {
			t.Fatalf("attempt %d: timeout in ordinary space got ok=%v outcome=%q err=%v", i+1, ok, outcome, err)
		}
	}
	if len(c.Pending()) != 0 {
		t.Fatalf("timeout in ordinary space raised unexpected card: %+v", c.Pending())
	}
	// An unlisted source has no track defaults to fall back to, even when its empty slug matches main.
	c.checkMutation(t, ctx, "missing_source_tag_timeout", "missing-source", "qa-main", "qa-main", "conversation_send")
}

func (c OutboundChecks) CheckDescendant(t *testing.T, ctx context.Context) {
	t.Helper()
	for _, tool := range []string{"agent_send", "conversation_send"} {
		ok, outcome, err := c.Confirm(ctx, "qa-machine", "qa-plain-1", "box", "child-plain", false, tool, relayText, "summary", nil)
		if err != nil || !ok || outcome != "" {
			t.Fatalf("%s to own custody descendant got ok=%v outcome=%q err=%v", tool, ok, outcome, err)
		}
	}
}

func (c OutboundChecks) CheckLocalTask(t *testing.T, ctx context.Context,
	confirm func(context.Context, string, string, string, string, string, json.RawMessage) (bool, string, error),
	add func(context.Context, string, string, []string, string, string) error) {
	t.Helper()
	if ok, _, err := confirm(ctx, "qa-machine", "qa-main", "task_create", "Local task", "summary", nil); err != nil || !ok {
		t.Fatalf("local task: allowed=%v err=%v", ok, err)
	}
	if err := add(ctx, db.InfoCategoryConversation, "qa-main", []string{"legal_id"}, db.InfoCategoryByUser, ""); err != nil {
		t.Fatal(err)
	}
}

func (c OutboundChecks) CheckHandoffs(t *testing.T, ctx context.Context) {
	t.Helper()
	for _, tc := range []struct{ source, machine, target, tool, text string }{
		{"qa-main", "", "", "task_create", relayText},
		{"qa-plain-1", "box", "stranger-agent", "agent_send", relayText},
		{"qa-health-1", "box", "child-health", "agent_send", "Sleep duration 7h"},
		{"qa-health-1", "", "", "task_create", "Sleep duration 7h"},
		{"qa-main", "qa-machine", "qa-health-1", "a2a_send", relayText},
		{"qa-main", "", "", "message_send", relayText},
	} {
		done := make(chan bool, 1)
		go func() {
			allowed, outcome, err := c.Confirm(ctx, "qa-machine", tc.source, tc.machine, tc.target, false, tc.tool, tc.text, "summary", nil)
			done <- !allowed && err == nil && outcome == proto.OutcomeDeclined
		}()
		c.answer(t, ctx, tc.source, tc.tool, false)
		if !<-done {
			t.Fatalf("expected a declined transfer for %+v", tc)
		}
	}
}

func (c OutboundChecks) CheckRelays(t *testing.T, ctx context.Context) {
	const source, main, send = "qa-plain-1", "qa-main", "conversation_send"
	for _, target := range []string{main, "peer"} {
		t.Run("keep_"+target, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]any{"id": target, "text": relayText, "wake": false})
			before := c.TagCalls()
			out, err := c.Send(ctx, source, raw)
			if c.TagCalls() != before || len(c.Pending()) != 0 {
				t.Fatal("internal relay invoked the handoff classifier or requested approval")
			}
			if err != nil || !strings.Contains(out, "without waking it") || !c.Kept(target, source, relayText) {
				t.Fatalf("quiet relay was not kept for %s: %q %v", target, out, err)
			}
		})
	}
	for _, expire := range []bool{false, true} {
		done := make(chan error, 1)
		go func() {
			raw, _ := json.Marshal(map[string]any{"id": "other", "text": relayText, "wake": false})
			_, err := c.Send(ctx, source, raw)
			done <- err
		}()
		c.answer(t, ctx, source, send, expire)
		err := <-done
		if err == nil || !strings.Contains(err.Error(), "nothing was sent") || c.Kept("other", source, relayText) {
			t.Fatalf("refused relay, expired=%t: %v", expire, err)
		}
		if expire {
			if strings.Contains(err.Error(), "declined") || !strings.Contains(err.Error(), "did NOT decline") {
				t.Fatalf("expiry was reported as a decision: %v", err)
			}
		} else if err.Error() != "The user declined on the phone: nothing was sent." {
			t.Fatalf("unexpected decline: %v", err)
		}
	}
	for _, from := range []string{"qa-health-1", "confirm", "redact", "restricted", "unregistered", "missing-source", "guest-source", "outward-source"} {
		c.checkMutation(t, ctx, "from_"+from, from, main, main, send)
	}
	for _, kind := range []string{"foreign", "agent", "deleted", "hidden", "noted-health", "noted-restricted", "noted-plain"} {
		c.checkMutation(t, ctx, "from_"+strings.ReplaceAll(kind, "-", "_"), kind+"-source", main, main, send)
	}
	for _, to := range []string{"missing", "agent", "foreign", "outward", "guest", "noted", "qa-health-1",
		"deleted", "hidden", "restricted", "other_plain", "noted-restricted", "noted-plain"} {
		c.checkMutation(t, ctx, "to_"+to, source, to, to, send)
	}
	c.checkTarget(t, ctx, "to_wrong_machine", source, proto.Session{MachineID: "box", SessionID: main, Assistant: true}, main, send)
	c.checkTarget(t, ctx, "same_space_stale_main", source, proto.Session{MachineID: "qa-machine", SessionID: "peer", Space: "qa-plain", Assistant: true}, "peer", send)
	c.checkMutation(t, ctx, "unknown_to_other", "missing-source", "other", main, send)
	c.checkMutation(t, ctx, "unknown_rename", "missing-source", main, main, "conversation_rename")
	for _, id := range []string{"noted-restricted", "other_plain"} {
		t.Run("quiet_to_"+id, func(t *testing.T) {
			c.Main(t, id)
			raw, _ := json.Marshal(map[string]any{"id": id, "text": relayText, "wake": false})
			done := make(chan error, 1)
			go func() {
				_, err := c.Send(ctx, source, raw)
				done <- err
			}()
			c.answer(t, ctx, source, send, false)
			if err := <-done; err == nil || !strings.Contains(err.Error(), "declined") || c.Kept(id, source, relayText) {
				t.Fatalf("unexpected delivery result for %s: %v", id, err)
			}
		})
	}
	c.checkMutation(t, ctx, "unconfigured", source, main, "", send)
	c.checkMutation(t, ctx, "from_main", main, source, main, send)
	for _, tool := range []string{"conversation_rename", "conversation_archive", "conversation_unarchive", "conversation_tags_set"} {
		c.checkMutation(t, ctx, tool, source, main, main, tool)
	}
}

func (c OutboundChecks) CheckPrivate(t *testing.T, ctx context.Context, requireRecording func(testing.TB),
	sent func(string, string), started func(string, string, bool, bool), active func(string, string) bool) {
	t.Run("Just me", func(t *testing.T) {
		requireRecording(t)
		for _, id := range []string{"private", "private-source"} {
			sent("qa-machine", id)
			started("qa-machine", id, true, false)
			if !active("qa-machine", id) {
				t.Fatal("private turn did not start")
			}
		}
		c.checkMutation(t, ctx, "private_source", "private-source", "qa-main", "qa-main", "conversation_send")
		c.checkMutation(t, ctx, "private_main", "qa-plain-1", "private", "private", "conversation_send")
	})
}

func (c OutboundChecks) CheckOutwardContext(t *testing.T, ctx context.Context) {
	c.checkMutation(t, ctx, "outward_context", "qa-plain-1", "qa-main", "qa-main", "conversation_send")
}

func (c OutboundChecks) checkMutation(t *testing.T, ctx context.Context, name, from, to, configured, tool string) {
	target := proto.Session{MachineID: "qa-machine", SessionID: to, Assistant: true}
	if to == "qa-plain-1" {
		target.Space = "qa-plain"
	}
	c.checkTarget(t, ctx, name, from, target, configured, tool)
}

func (c OutboundChecks) checkTarget(t *testing.T, ctx context.Context, name, from string, target proto.Session, configured, tool string) {
	t.Run(name, func(t *testing.T) {
		c.Main(t, configured)
		done := make(chan error, 1)
		go func() { done <- c.Mutate(ctx, from, target, tool, relayText, "summary", nil, "nothing changed") }()
		c.answer(t, ctx, from, tool, false)
		if err := <-done; err == nil || !strings.Contains(err.Error(), "declined") {
			t.Fatalf("expected the owner decline, got %v", err)
		}
	})
}

func (c OutboundChecks) CheckSegment(t *testing.T, ctx context.Context, root func(context.Context, string) string) {
	if root(ctx, "main-segment") != "qa-main" {
		t.Fatal("fixture must resolve the physical segment to main")
	}
	c.checkMutation(t, ctx, "to_main_physical_segment", "qa-plain-1", "main-segment", "qa-main", "conversation_send")
}

func (c OutboundChecks) CheckUnavailableTodos(t *testing.T, ctx context.Context, load func(context.Context) error) {
	if load(ctx) == nil {
		t.Fatal("expected the task inventory to be unavailable")
	}
	c.checkMutation(t, ctx, "todos_unavailable", "qa-plain-1", "qa-main", "qa-main", "conversation_send")
}

func (c OutboundChecks) CheckStaleSource(t *testing.T, ctx context.Context) {
	c.checkMutation(t, ctx, "from_stale_space", "qa-health-1", "qa-main", "qa-main", "conversation_send")
}

var relayTaskCases = []struct {
	name, space, origin string
	internal            bool
}{
	{name: "health", space: "health"},
	{name: "confirm", space: "confirm"},
	{name: "redact", space: "redact"},
	{name: "restricted", space: "restricted"},
	{name: "restricted-origin", space: "other-plain", origin: "restricted"},
	{name: "restricted-note", space: "other-plain", origin: "noted-restricted"},
	{name: "ordinary", space: "other-plain", internal: true},
}

// Each case starts with a fresh conversation so a prior approval or queued report cannot satisfy the check.
func (c OutboundChecks) CheckTaskRelays(t *testing.T, ctx context.Context, bind func(machine, session, space, origin string) bool) {
	for _, tc := range relayTaskCases {
		for _, endpoint := range []string{"sender", "recipient"} {
			id := endpoint + "-" + tc.name
			t.Run("active_task_"+id, func(t *testing.T) {
				from, to := "qa-plain-1", "qa-main"
				if endpoint == "sender" {
					from = id
				} else {
					to = id
				}
				c.Main(t, to)
				if !bind("qa-machine", id, tc.space, tc.origin) {
					t.Fatal("expected an active task with the requested Space link")
				}
				text := relayText + " for " + id // A distinct input also tests the classifier on a cache miss.
				raw, _ := json.Marshal(map[string]any{"id": to, "text": text, "wake": false})
				before := c.TagCalls()
				if tc.internal {
					out, err := c.Send(ctx, from, raw)
					if err != nil || c.TagCalls() != before || len(c.Pending()) != 0 || !c.Kept(to, from, text) {
						t.Fatalf("ordinary task report was not kept internally: %q %v", out, err)
					}
					return
				}
				done := make(chan error, 1)
				go func() {
					_, err := c.Send(ctx, from, raw)
					done <- err
				}()
				c.answer(t, ctx, from, "conversation_send", false)
				if err := <-done; err == nil || !strings.Contains(err.Error(), "declined") || c.TagCalls() <= before || c.Kept(to, from, text) {
					t.Fatalf("expected a screened, declined report with no delivery: %v", err)
				}
			})
		}
	}
	c.Main(t, "qa-main")
	t.Run("descendant_keeps_existing_policy", func(t *testing.T) {
		c.Main(t, "task-parent")
		defer c.Main(t, "qa-main")
		if !bind("qa-machine", "task-parent", "health", "") || !bind("box", "task-child", "restricted", "") {
			t.Fatal("missing task links for the custody check")
		}
		ok, outcome, err := c.Confirm(ctx, "qa-machine", "task-parent", "box", "task-child", false, "conversation_send", relayText, "summary", nil)
		if err != nil || !ok || outcome != "" {
			t.Fatalf("custody descendant: allowed=%v outcome=%q err=%v", ok, outcome, err)
		}
	})
}
