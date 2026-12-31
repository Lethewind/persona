//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	inboxGroupStateSource = "example-chat"
	inboxGroupStateThread = "chat:room"
	inboxGroupStateLast   = "m10"
)

var inboxGroupStateAt = time.Date(2026, 11, 13, 6, 30, 0, 0, time.UTC)

// inboxGroupStateContent is the event content a state report must never replace.
type inboxGroupStateContent struct {
	Title   string
	Summary string
	Reason  string
	Tier    string
	Count   int
	Meta    string
	Rules   string
	Preview string
	Sender  string
}

func inboxGroupStateContentOf(it *record.InboxItem) inboxGroupStateContent {
	return inboxGroupStateContent{Title: it.Title, Summary: it.Summary, Reason: it.Reason, Tier: it.Tier,
		Count: it.Count, Meta: string(it.Meta), Rules: it.Rules, Preview: it.Preview, Sender: it.Sender}
}

func assertInboxGroupStateContent(t *testing.T, before inboxGroupStateContent, it *record.InboxItem) {
	t.Helper()
	after := inboxGroupStateContentOf(it)
	for _, check := range []struct{ name, before, after string }{
		{"title", before.Title, after.Title},
		{"summary", before.Summary, after.Summary},
		{"reason", before.Reason, after.Reason},
		{"tier", before.Tier, after.Tier},
		{"count", strconv.Itoa(before.Count), strconv.Itoa(after.Count)},
		{"meta", before.Meta, after.Meta},
		{"rules", before.Rules, after.Rules},
		{"preview", before.Preview, after.Preview},
		{"sender", before.Sender, after.Sender},
	} {
		if check.before != check.after {
			t.Errorf("%s changed from %q to %q", check.name, check.before, check.after)
		}
	}
}

func inboxGroupStateTestHub(t *testing.T, twinEnabled bool) *inboxHub {
	t.Helper()
	h := newInboxHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = twinEnabled })
	return h
}

func inboxGroupStateTestItem(h *inboxHub, id string, withConversation bool) *record.InboxItem {
	now := time.Date(2026, 11, 13, 6, 0, 0, 0, time.UTC)
	it := &record.InboxItem{
		ID: id, Source: inboxGroupStateSource, Kind: KindGroup,
		Title: "Original title", Sender: "Original sender", Preview: "Original preview",
		Count: 7, StartedAt: now.Add(-time.Hour), UpdatedAt: now,
		Tier: record.TierAction, Summary: "Original summary", Reason: "Original reason",
		Last: inboxGroupStateLast, TriagedAt: inboxGroupStateLast, TriagedBy: "model",
		Context: "Original context", Rules: "Original source rules",
		Meta:     json.RawMessage(`{"messages":["m10"],"owner":"original"}`),
		Group:    &InboxGroup{Connector: inboxGroupStateSource, Thread: inboxGroupStateThread},
		Chain:    []record.InboxChainEntry{{ID: "c1", At: now, Kind: record.ChainReceived, Text: "Original received step"}},
		ChainSeq: 1,
	}
	if withConversation {
		it.Agent = &record.InboxAgent{State: record.AgentRunning, MachineID: "server", SessionID: "session-1", Of: inboxGroupStateLast}
		it.Handling = &InboxHandling{Owner: record.HandlingOwner, State: record.HandlingDone,
			MachineID: "server", SessionID: "session-1", Since: &now}
	}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[id] = it
	h.Service.inbox.Release()
	return it
}

// inboxGroupStateReport deliberately carries replacement content: only read, done, at and last may be read.
func inboxGroupStateReport(it *record.InboxItem, read bool, done string) connector.InboxThing {
	thread := ""
	if it.Group != nil {
		thread = it.Group.Thread
	}
	return connector.InboxThing{
		Thread: thread, Kind: KindGroup, ID: it.ID,
		Group: &connector.ThingGroup{Batch: "", New: []string{}},
		Read:  read, Done: done, At: inboxGroupStateAt, Last: it.Last,
		Title: "Replacement title", Sender: "Replacement sender", Preview: "Replacement preview",
		Context: "Replacement context", Tier: connector.TierNoise, Why: "Replacement reason",
		Rules: "Replacement source rules", Meta: json.RawMessage(`{"replacement":true}`),
		Extra: &connector.ThingExtra{Count: 99},
	}
}

func inboxGroupStateTestSource() assistantwire.InboxSource {
	return assistantwire.InboxSource{ID: inboxGroupStateSource, Name: "Example chat", Group: true}
}

func inboxGroupStateSelfReplies(it *record.InboxItem) []record.InboxChainEntry {
	var out []record.InboxChainEntry
	for _, entry := range it.Chain {
		if entry.Kind == record.ChainSelfReplied {
			out = append(out, entry)
		}
	}
	return out
}

func requireInboxGroupStateChange(t *testing.T, rest []connector.InboxThing, changed []ledger.Ref, want ledger.Ref) {
	t.Helper()
	if len(rest) != 0 {
		t.Fatalf("state reports left as ordinary things: %+v", rest)
	}
	if len(changed) != 1 || changed[0] != want {
		t.Fatalf("changed = %+v, want only %s", changed, want.ID())
	}
}

func requireInboxGroupStateIgnored(t *testing.T, rest []connector.InboxThing, changed []ledger.Ref) {
	t.Helper()
	if len(rest) != 0 {
		t.Fatalf("state reports left as ordinary things: %+v", rest)
	}
	if len(changed) != 0 {
		t.Fatalf("ignored state changed items: %+v", changed)
	}
}

func requireInboxGroupStatePending(t *testing.T, it *record.InboxItem, name, text string) {
	t.Helper()
	if it.Agent == nil || len(it.Agent.Pending) != 1 {
		t.Fatalf("pending notes = %+v, want one %s", it.Agent, name)
	}
	note := it.Agent.Pending[0]
	if note.Name != name || note.Text != text || !it.Agent.Wake {
		t.Fatalf("pending note = %+v, wake = %v; want %s with text %q and wake", note, it.Agent.Wake, name, text)
	}
}

// A reply with a processing conversation stays open, records its source position, and wakes that conversation once.
// Read is also true here to pin replied's precedence over read-only handling.
func TestInboxGroupStateHandledRepliedNotifiesOnce(t *testing.T) {
	h := inboxGroupStateTestHub(t, true)
	h.f.hello.Owner = "示例用户"
	setSettings(t, h.Service, func(v *Settings) { v.Zone = timezone.Named("Asia/Shanghai") })
	it := inboxGroupStateTestItem(h, "event-replied", true)
	before := inboxGroupStateContentOf(it)
	report := inboxGroupStateReport(it, true, connector.DoneReplied)

	rest, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
	if !it.Open() || it.DoneAt != nil || it.DoneBy != "" {
		t.Fatalf("a handled reply archived the item: %+v", it)
	}
	entries := inboxGroupStateSelfReplies(it)
	if len(entries) != 1 {
		t.Fatalf("self_replied entries = %+v, want one", entries)
	}
	entry := entries[0]
	if entry.Via != it.Source || entry.Link == nil || entry.Link.Type != record.LinkSource || entry.Link.Position != inboxGroupStateLast {
		t.Fatalf("self_replied = %+v, want via %s and a source link at %s", entry, it.Source, inboxGroupStateLast)
	}
	if it.Handling == nil || it.Handling.State != record.HandlingLooking {
		t.Fatalf("handling = %+v, want looking", it.Handling)
	}
	localTime := "2026-11-13 14:30"
	requireInboxGroupStatePending(t, it, prompts.NoteSelfReplied, localTime)

	// A repeated report neither appends another position marker nor queues another note.
	rest, changed = h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateIgnored(t, rest, changed)
	if len(inboxGroupStateSelfReplies(it)) != 1 {
		t.Fatalf("repeated report duplicated the chain: %+v", it.Chain)
	}
	requireInboxGroupStatePending(t, it, prompts.NoteSelfReplied, localTime)

	h.Service.deliverPending(context.Background())
	notes := notesOf(h.f, "session-1")
	if len(notes) != 1 {
		t.Fatalf("delivered notes = %q, want one", notes)
	}
	want := prompts.RenderInboxHandlingNote(prompts.NoteSelfReplied,
		prompts.InboxHandlingNote{Owner: "示例用户", Text: localTime})
	if inboxTestNotificationText(notes[0]) != want || !strings.Contains(notes[0], localTime) {
		t.Fatalf("delivered note = %q, want %q with the source time in the user's zone", notes[0], want)
	}

	// Delivery does not make a repeated source report new again.
	rest, changed = h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateIgnored(t, rest, changed)
	h.Service.deliverPending(context.Background())
	if again := notesOf(h.f, "session-1"); len(again) != 1 {
		t.Fatalf("repeated report delivered another note: %q", again)
	}
	assertInboxGroupStateContent(t, before, it)
}

// The reply's position outlives the chain's cap (#8424): once chainMax later steps at the same Last push its
// self_replied entry out of the chain, the same report repeated is still not another reply. It adds no entry, note or
// wake, and leaves the follow-up, the suggestion and the draft the conversation has since as they are.
func TestInboxGroupStateRepliedOnceAfterChainEviction(t *testing.T) {
	ctx := context.Background()
	h := inboxGroupStateTestHub(t, true)
	setSettings(t, h.Service, func(v *Settings) { v.Zone = timezone.Named("UTC") })
	it := inboxGroupStateTestItem(h, "event-replied-evicted", true)
	report := inboxGroupStateReport(it, false, connector.DoneReplied)

	rest, changed := h.Service.inbox.sources.ApplyGroupStates(ctx, inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
	requireInboxGroupStatePending(t, it, prompts.NoteSelfReplied, "2026-11-13 06:30")
	h.Service.deliverPending(ctx)
	if _, _, err := h.Service.suggest(ctx, "session-1", assist.SuggestIn{Recap: "Synthetic recap after the source reply", ProcessingTurn: inboxTestProcessingTurn(h, "session-1")}); err != nil {
		t.Fatal(err)
	}
	if notes := notesOf(h.f, "session-1"); len(notes) != 1 {
		t.Fatalf("delivered notes = %q, want one", notes)
	}

	// The conversation goes on at the same position: a check made and due, a suggestion with its old-App draft, and
	// chainMax steps of its own, which push the reply's entry out of the chain.
	h.Service.inbox.Hold()
	checkAt := time.Now().UTC().Add(3 * time.Hour).Truncate(time.Second)
	it.Follow = &InboxFollow{Who: "Example teammate", Next: "Wait for the synthetic answer", CheckAt: &checkAt, Checks: 2, Due: true}
	it.SuggestSeq++
	it.Suggestion = &record.InboxSuggestion{Version: it.SuggestSeq, Kind: record.SuggestReply, Text: "Later synthetic reply", At: time.Now().UTC()}
	it.Agent.State, it.Agent.Draft = record.AgentDrafted, "Later synthetic reply"
	for i := range chainMax {
		h.Service.inbox.ChainAdd(it, record.InboxChainEntry{Kind: ChainReported, Via: record.ViaAssistant, Text: "Synthetic step " + strconv.Itoa(i)})
	}
	evicted, last := len(inboxGroupStateSelfReplies(it)) == 0, it.Last
	pending, wake, deferred := len(it.Agent.Pending), it.Agent.Wake, it.Agent.DeferredAt
	handling := it.Handling.State
	before := string(rawJSON(it))
	h.Service.inbox.Release()
	if !evicted || last != inboxGroupStateLast {
		t.Fatalf("setup: the reply's entry is still in the chain, or Last moved to %q: %+v", last, it.Chain)
	}

	rest, changed = h.Service.inbox.sources.ApplyGroupStates(ctx, inboxGroupStateTestSource(), []connector.InboxThing{report})
	h.Service.inbox.Hold()
	after := string(rawJSON(it))
	replies := len(inboxGroupStateSelfReplies(it))
	pendingAfter, wakeAfter, deferredAfter := len(it.Agent.Pending), it.Agent.Wake, it.Agent.DeferredAt
	handlingAfter := it.Handling.State
	follow := *it.Follow
	suggestion, draft, agentState := record.CurrentSuggestion(it), it.Agent.Draft, it.Agent.State
	h.Service.inbox.Release()
	if replies != 0 {
		t.Errorf("the repeated report recorded another self_replied step: %d", replies)
	}
	if pendingAfter != pending || wakeAfter != wake || (deferredAfter == nil) != (deferred == nil) || handlingAfter != handling {
		t.Errorf("the repeated report woke the conversation: pending %d -> %d, wake %v -> %v, deferred %v -> %v, handling %q -> %q",
			pending, pendingAfter, wake, wakeAfter, deferred, deferredAfter, handling, handlingAfter)
	}
	if follow.CheckAt == nil || !follow.CheckAt.Equal(checkAt) || follow.Checks != 2 || !follow.Due {
		t.Errorf("the repeated report reset the follow-up: %+v, want check_at %v, two checks and due", follow, checkAt)
	}
	if suggestion == nil || suggestion.Text != "Later synthetic reply" || draft != "Later synthetic reply" || agentState != record.AgentDrafted {
		t.Errorf("the repeated report cleared the suggestion or draft: suggestion=%+v draft=%q state=%q", suggestion, draft, agentState)
	}
	if after != before {
		t.Errorf("the repeated report changed the item:\nbefore: %s\nafter:  %s", before, after)
	}
	requireInboxGroupStateIgnored(t, rest, changed)
	h.Service.deliverPending(ctx)
	if notes := notesOf(h.f, "session-1"); len(notes) != 1 {
		t.Fatalf("delivered notes = %q, want still one", notes)
	}
}

// A "replied" report that is Persona's own confirmed reply is not the owner answering elsewhere: the source cannot tell
// them apart, so the manager must (the ownSend guard). With or without the read marker the event keeps waiting on the
// other side, unchanged, with no self_replied step and no note to the conversation.
func TestInboxGroupStateOwnConfirmedReplyKeepsWaiting(t *testing.T) {
	for _, read := range []bool{true, false} {
		t.Run(fmt.Sprintf("read=%v", read), func(t *testing.T) {
			h := inboxGroupStateTestHub(t, true)
			it := inboxGroupStateTestItem(h, "event-own-send", true)
			// What a confirmed reply leaves: waiting on the other side, SentOf = the item's Last.
			it.Handling.State = record.HandlingWaiting
			it.Agent.SentOf = it.Last
			report := inboxGroupStateReport(it, read, connector.DoneReplied)
			before := string(rawJSON(it))

			rest, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
			requireInboxGroupStateIgnored(t, rest, changed)
			if got := string(rawJSON(it)); got != before {
				t.Fatalf("Persona's own confirmed reply changed the item:\nbefore: %s\nafter:  %s", before, got)
			}
			if !it.Open() || it.Handling.State != record.HandlingWaiting || it.Agent.Wake || len(it.Agent.Pending) != 0 ||
				len(inboxGroupStateSelfReplies(it)) != 0 {
				t.Fatalf("Persona's own confirmed reply did not keep waiting: item=%+v agent=%+v", it, it.Agent)
			}
		})
	}
}

// A read with a processing conversation sets Read and asks it to look, without adding a chain entry.
func TestInboxGroupStateHandledReadNotifiesOnce(t *testing.T) {
	h := inboxGroupStateTestHub(t, true)
	h.f.hello.Owner = "示例用户"
	it := inboxGroupStateTestItem(h, "event-read", true)
	before := inboxGroupStateContentOf(it)
	beforeChain := len(it.Chain)
	report := inboxGroupStateReport(it, true, "")

	rest, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
	if !it.Read || !it.Open() || it.DoneAt != nil || it.DoneBy != "" {
		t.Fatalf("read result = %+v, want read and open", it)
	}
	if len(it.Chain) != beforeChain {
		t.Fatalf("read added a chain entry: %+v", it.Chain)
	}
	if it.Handling == nil || it.Handling.State != record.HandlingLooking {
		t.Fatalf("handling = %+v, want looking", it.Handling)
	}
	requireInboxGroupStatePending(t, it, prompts.NoteSelfRead, "")

	rest, changed = h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateIgnored(t, rest, changed)
	if len(it.Chain) != beforeChain {
		t.Fatalf("repeated read added a chain entry: %+v", it.Chain)
	}
	requireInboxGroupStatePending(t, it, prompts.NoteSelfRead, "")

	h.Service.deliverPending(context.Background())
	notes := notesOf(h.f, "session-1")
	want := prompts.RenderInboxHandlingNote(prompts.NoteSelfRead, prompts.InboxHandlingNote{Owner: "示例用户"})
	if len(notes) != 1 || inboxTestNotificationText(notes[0]) != want {
		t.Fatalf("delivered notes = %q, want %q", notes, want)
	}
	rest, changed = h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateIgnored(t, rest, changed)
	h.Service.deliverPending(context.Background())
	if again := notesOf(h.f, "session-1"); len(again) != 1 {
		t.Fatalf("repeated read delivered another note: %q", again)
	}
	assertInboxGroupStateContent(t, before, it)
}

// New messages clear Read and advance Last. The old read marker must not mark the new version read or wake its chat.
func TestInboxGroupStateRejectsStaleLast(t *testing.T) {
	for _, tc := range []struct {
		name string
		read bool
		done string
	}{
		{name: "replied", read: true, done: connector.DoneReplied},
		{name: "read cleared by a new message", read: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := inboxGroupStateTestHub(t, true)
			it := inboxGroupStateTestItem(h, "event-stale", true)
			it.Last = "m11"
			it.Read = false // what a new appended message leaves
			before := inboxGroupStateContentOf(it)
			beforeChain := len(it.Chain)
			report := inboxGroupStateReport(it, tc.read, tc.done)
			report.Last = inboxGroupStateLast // the state was observed at m10, before m11 arrived

			rest, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
			requireInboxGroupStateIgnored(t, rest, changed)
			if it.Read || len(it.Chain) != beforeChain || len(inboxGroupStateSelfReplies(it)) != 0 {
				t.Fatalf("stale state changed the item: %+v", it)
			}
			if it.Agent.Wake || len(it.Agent.Pending) != 0 || it.Handling.State != record.HandlingDone {
				t.Fatalf("stale state woke or moved the conversation: agent=%+v handling=%+v", it.Agent, it.Handling)
			}
			assertInboxGroupStateContent(t, before, it)
		})
	}
}

// Without an established processing conversation, a reply records itself and files the event as replied.
func TestInboxGroupStateWithoutConversationReplied(t *testing.T) {
	for _, tc := range []struct {
		name  string
		agent *record.InboxAgent
	}{
		{name: "no agent"},
		{name: "no session yet", agent: &record.InboxAgent{State: record.AgentQueued, MachineID: "server"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := inboxGroupStateTestHub(t, true)
			it := inboxGroupStateTestItem(h, "event-replied", false)
			it.Agent = tc.agent
			before := inboxGroupStateContentOf(it)
			report := inboxGroupStateReport(it, true, connector.DoneReplied) // replied wins over read-only

			rest, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
			requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
			if it.Open() || it.DoneAt == nil || it.DoneBy != connector.DoneReplied {
				t.Fatalf("reply filing = %+v, want done_by replied", it)
			}
			entries := inboxGroupStateSelfReplies(it)
			if len(entries) != 1 || entries[0].Via != it.Source || entries[0].Link == nil ||
				entries[0].Link.Type != record.LinkSource || entries[0].Link.Position != inboxGroupStateLast {
				t.Fatalf("self_replied entries = %+v", entries)
			}
			if it.Agent != nil && (it.Agent.Wake || len(it.Agent.Pending) != 0) {
				t.Fatalf("an item without a processing conversation was woken: %+v", it.Agent)
			}

			rest, changed = h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
			requireInboxGroupStateIgnored(t, rest, changed)
			if len(inboxGroupStateSelfReplies(it)) != 1 {
				t.Fatalf("repeated reply duplicated the chain: %+v", it.Chain)
			}
			assertInboxGroupStateContent(t, before, it)
		})
	}
}

// Read-only filing follows the item's tier: FYI and noise close, while an action stays open but read.
func TestInboxGroupStateWithoutConversationReadByTier(t *testing.T) {
	for _, tc := range []struct {
		tier     string
		done     bool
		openTier string
	}{
		{tier: record.TierFYI, done: true},
		{tier: TierNoise, done: true},
		{tier: record.TierAction, openTier: record.TierAction},
	} {
		t.Run(tc.tier, func(t *testing.T) {
			h := inboxGroupStateTestHub(t, true)
			it := inboxGroupStateTestItem(h, "event-read", false)
			it.Tier = tc.tier
			before := inboxGroupStateContentOf(it)
			beforeChain := len(it.Chain)
			report := inboxGroupStateReport(it, true, "")

			rest, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
			requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
			if !it.Read {
				t.Fatal("read-only report did not set Read")
			}
			if tc.done {
				if it.Open() || it.DoneAt == nil || it.DoneBy != connector.DoneRead {
					t.Fatalf("read filing = %+v, want done_by read", it)
				}
			} else if !it.Open() || it.DoneAt != nil || it.DoneBy != "" || it.Tier != tc.openTier {
				t.Fatalf("action read = %+v, want open and unchanged tier", it)
			}
			if !tc.done && len(it.Chain) != beforeChain {
				t.Fatalf("an action read added a chain entry: %+v", it.Chain)
			}
			if len(inboxGroupStateSelfReplies(it)) != 0 {
				t.Fatalf("read-only report recorded a reply: %+v", it.Chain)
			}

			rest, changed = h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
			requireInboxGroupStateIgnored(t, rest, changed)
			assertInboxGroupStateContent(t, before, it)
		})
	}
}

// Invalid targets and reports with no recognized state are consumed but change nothing.
func TestInboxGroupStateRejectsInvalidTargets(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*record.InboxItem, *connector.InboxThing)
	}{
		{name: "already done", mutate: func(it *record.InboxItem, _ *connector.InboxThing) {
			doneAt := inboxGroupStateAt
			it.DoneAt, it.DoneBy = &doneAt, "user"
		}},
		{name: "another connector", mutate: func(it *record.InboxItem, _ *connector.InboxThing) {
			it.Group.Connector = "another-source"
		}},
		{name: "another conversation", mutate: func(_ *record.InboxItem, report *connector.InboxThing) {
			report.Thread = "chat:another"
		}},
		{name: "conversation prefix followed by a letter", mutate: func(it *record.InboxItem, _ *connector.InboxThing) {
			it.Group.Thread = inboxGroupStateThread + "mate"
		}},
		{name: "conversation prefix followed by a digit", mutate: func(it *record.InboxItem, _ *connector.InboxThing) {
			it.Group.Thread = inboxGroupStateThread + "2"
		}},
		{name: "conversation prefix followed by underscore", mutate: func(it *record.InboxItem, _ *connector.InboxThing) {
			it.Group.Thread = inboxGroupStateThread + "_topic"
		}},
		{name: "conversation prefix followed by hyphen", mutate: func(it *record.InboxItem, _ *connector.InboxThing) {
			it.Group.Thread = inboxGroupStateThread + "-topic"
		}},
		{name: "parent event is not a child of the report", mutate: func(it *record.InboxItem, _ *connector.InboxThing) {
			it.Group.Thread = "chat"
		}},
		{name: "not a grouped event", mutate: func(it *record.InboxItem, report *connector.InboxThing) {
			it.Group = nil
			report.Thread = inboxGroupStateThread
		}},
		{name: "unknown item id", mutate: func(_ *record.InboxItem, report *connector.InboxThing) {
			report.ID = "event-missing"
		}},
		{name: "neither read nor replied", mutate: func(_ *record.InboxItem, report *connector.InboxThing) {
			report.Read, report.Done = false, ""
		}},
		{name: "unsupported done value", mutate: func(_ *record.InboxItem, report *connector.InboxThing) {
			report.Read, report.Done = false, connector.DoneRead
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := inboxGroupStateTestHub(t, true)
			it := inboxGroupStateTestItem(h, "event-target", true)
			report := inboxGroupStateReport(it, true, "")
			tc.mutate(it, &report)
			before := inboxGroupStateContentOf(it)
			beforeJSON := string(rawJSON(it))
			beforeChain := len(it.Chain)
			wasOpen, doneBy := it.Open(), it.DoneBy

			rest, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
			requireInboxGroupStateIgnored(t, rest, changed)
			if it.Read || it.Open() != wasOpen || it.DoneBy != doneBy || len(it.Chain) != beforeChain {
				t.Fatalf("invalid target changed the item: %+v", it)
			}
			if it.Agent.Wake || len(it.Agent.Pending) != 0 || it.Handling.State != record.HandlingDone {
				t.Fatalf("invalid target woke or moved the conversation: agent=%+v handling=%+v", it.Agent, it.Handling)
			}
			if got := string(rawJSON(it)); got != beforeJSON {
				t.Fatalf("invalid target mutated the item:\nbefore: %s\nafter:  %s", beforeJSON, got)
			}
			h.Service.inbox.Hold()
			itemCount := len(h.Service.inbox.look().Items())
			h.Service.inbox.Release()
			if itemCount != 1 {
				t.Fatalf("invalid target changed the item set to %d items", itemCount)
			}
			assertInboxGroupStateContent(t, before, it)
		})
	}
}

// sameConversation accepts a nested topic, while the boundary rejection cases above reject mere id prefixes.
func TestInboxGroupStateAcceptsNestedConversation(t *testing.T) {
	h := inboxGroupStateTestHub(t, false)
	it := inboxGroupStateTestItem(h, "event-topic", false)
	report := inboxGroupStateReport(it, true, "")
	it.Group.Thread = inboxGroupStateThread + "/topic:1"
	before := inboxGroupStateContentOf(it)

	rest, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
	if !it.Read || !it.Open() {
		t.Fatalf("nested conversation read = %+v, want read and open", it)
	}
	assertInboxGroupStateContent(t, before, it)
}

// Source rules on a state report are required by some connectors but are not new triage input for the item.
func TestInboxGroupStateProcessesReportWithRules(t *testing.T) {
	h := inboxGroupStateTestHub(t, true)
	setSettings(t, h.Service, func(v *Settings) { v.Zone = timezone.Named("UTC") })
	it := inboxGroupStateTestItem(h, "event-rules", true)
	before := inboxGroupStateContentOf(it)
	report := inboxGroupStateReport(it, false, connector.DoneReplied)
	report.Rules = "User rules attached by the source; do not replace the item's rules"

	rest, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
	if len(inboxGroupStateSelfReplies(it)) != 1 {
		t.Fatalf("a report with rules was not processed: %+v", it.Chain)
	}
	if it.Rules != "Original source rules" {
		t.Fatalf("item rules changed to %q", it.Rules)
	}
	requireInboxGroupStatePending(t, it, prompts.NoteSelfReplied, "2026-11-13 06:30")
	assertInboxGroupStateContent(t, before, it)
}

// With the twin off, a reply records and waits without a wake, and a read only sets its flag; neither forces Looking.
func TestInboxGroupStateTwinDisabledOnlyRecords(t *testing.T) {
	for _, tc := range []struct {
		name string
		read bool
		done string
	}{
		{name: "replied", done: connector.DoneReplied},
		{name: "read", read: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := inboxGroupStateTestHub(t, false)
			it := inboxGroupStateTestItem(h, "event-disabled", true)
			it.Handling.State = record.HandlingWaiting
			before := inboxGroupStateContentOf(it)
			beforeChain := len(it.Chain)
			report := inboxGroupStateReport(it, tc.read, tc.done)

			rest, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
			requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
			if tc.done == connector.DoneReplied {
				if len(inboxGroupStateSelfReplies(it)) != 1 {
					t.Fatalf("disabled twin did not record the reply: %+v", it.Chain)
				}
			} else if !it.Read || len(it.Chain) != beforeChain {
				t.Fatalf("disabled twin read = %+v", it)
			}
			if !it.Open() || it.Agent.Wake || len(it.Agent.Pending) != 0 || it.Handling.State != record.HandlingWaiting {
				t.Fatalf("disabled twin dispatched work or forced looking: agent=%+v handling=%+v", it.Agent, it.Handling)
			}
			h.Service.deliverPending(context.Background())
			if notes := notesOf(h.f, "session-1"); len(notes) != 0 {
				t.Fatalf("disabled twin delivered notes: %q", notes)
			}
			assertInboxGroupStateContent(t, before, it)
		})
	}
}

// State separation keeps ordinary things and real batches in their original order for the existing connector paths.
func TestInboxGroupStateLeavesOrdinaryThings(t *testing.T) {
	h := inboxGroupStateTestHub(t, false)
	it := inboxGroupStateTestItem(h, "event-read", false)
	before := inboxGroupStateContentOf(it)
	report := inboxGroupStateReport(it, true, "")
	ordinary := connector.InboxThing{ID: "ordinary", Thread: "thread:ordinary"}
	batch := connector.InboxThing{Thread: inboxGroupStateThread,
		Group: &connector.ThingGroup{Batch: "batch-11", New: []string{"m11"}}, Last: "m11"}

	rest, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(),
		[]connector.InboxThing{ordinary, report, batch})
	if len(changed) != 1 || changed[0] != h.Service.inboxRef(it) {
		t.Fatalf("changed = %+v, want the read item", changed)
	}
	if len(rest) != 2 || rest[0].ID != ordinary.ID || rest[1].Group == nil || rest[1].Group.Batch != batch.Group.Batch {
		t.Fatalf("ordinary things were not preserved: %+v", rest)
	}
	if !it.Read {
		t.Fatal("the state report among ordinary things was not applied")
	}
	assertInboxGroupStateContent(t, before, it)
}

// Through collectSource, a real batch still reaches relateBatches while a state report updates its existing event.
func TestInboxGroupStateOrdinaryBatchStillGroups(t *testing.T) {
	batch := groupBatch()
	g := &groupLark{batch: batch, placed: map[string]bool{}, fallback: connector.GroupFallbackResult{
		New: []connector.GroupNew{{Key: "k1", Messages: []string{"m1060", "m1061"}, RuleTier: connector.TierAction}},
	}}
	h, _ := groupHub(t, g, nil)
	it := h.Service.inbox.look().Items()["lark:F1:1051"]
	before := inboxGroupStateContentOf(it)
	report := inboxGroupStateReport(it, true, "")
	src := sourceOf(g)
	src.Things = []connector.InboxThing{report, *batch}

	changed := h.Service.collectSource(context.Background(), src)
	if len(changed) != 1 || changed[0] != h.Service.inboxRef(it) {
		t.Fatalf("collectSource changed = %+v, want the state report's item", changed)
	}
	h.waitGrouping()
	appends, _, fallbacks := g.counts()
	if appends != 1 || fallbacks != 1 {
		t.Fatalf("ordinary batch did not reach grouping: appends=%d fallbacks=%d", appends, fallbacks)
	}
	h.Service.inbox.Hold()
	fresh := h.Service.inbox.look().Items()["lark:F1:1060"]
	read := it.Read
	h.Service.inbox.Release()
	if fresh == nil || fresh.Count != 2 {
		t.Fatalf("ordinary batch produced no grouped event: %+v", fresh)
	}
	if !read {
		t.Fatal("the state report was swallowed with the ordinary batch")
	}
	assertInboxGroupStateContent(t, before, it)
}

// A full collection round carries a state change through changed, RoundWrite and the normal item save.
func TestInboxGroupStateRoundSavesChange(t *testing.T) {
	h := inboxGroupStateTestHub(t, false)
	it := inboxGroupStateTestItem(h, "event-save", false)
	before := inboxGroupStateContentOf(it)
	report := inboxGroupStateReport(it, false, connector.DoneReplied)
	src := inboxGroupStateTestSource()
	src.Things = []connector.InboxThing{report}
	round := assistantwire.InboxRound{Epoch: "state-save", Seq: 1, Round: roundPoll,
		Names: map[string]string{src.ID: src.Name}, Sources: []assistantwire.InboxSource{src}}

	if err := h.Service.InboxCollected(context.Background(), round); err != nil {
		t.Fatalf("InboxCollected: %v", err)
	}
	h.st.imu.Lock()
	raw := append([]byte(nil), h.st.rows[it.ID]...)
	writes := h.st.ids[it.ID]
	h.st.imu.Unlock()
	if len(raw) == 0 || writes != 1 {
		t.Fatalf("saved bytes = %d, writes = %d; want one saved state change", len(raw), writes)
	}
	var saved record.InboxItem
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("saved item: %v", err)
	}
	if saved.DoneAt == nil || saved.DoneBy != connector.DoneReplied {
		t.Fatalf("saved item = %+v, want done_by replied", &saved)
	}
	entries := inboxGroupStateSelfReplies(&saved)
	if len(entries) != 1 || entries[0].Via != saved.Source || entries[0].Link == nil || entries[0].Link.Position != inboxGroupStateLast {
		t.Fatalf("saved self_replied entries = %+v", entries)
	}
	if saved.RepliedOf != inboxGroupStateLast {
		t.Fatalf("saved replied_of = %q, want %s", saved.RepliedOf, inboxGroupStateLast)
	}
	assertInboxGroupStateContent(t, before, &saved)
}

func TestGoldenInboxGroupStateNotes(t *testing.T) {
	golden(t, "inbox_group_state.self_replied", prompts.RenderInboxHandlingNote(prompts.NoteSelfReplied,
		prompts.InboxHandlingNote{Owner: "示例用户", Text: "2026-11-13 14:30"}))
	golden(t, "inbox_group_state.self_read", prompts.RenderInboxHandlingNote(prompts.NoteSelfRead,
		prompts.InboxHandlingNote{Owner: "示例用户"}))
}

// The user's reply after Persona's own (a new incoming message cleared SentOf) is theirs and is recorded.
func TestInboxGroupStateSelfRepliedAfterOwnSend(t *testing.T) {
	h := inboxGroupStateTestHub(t, true)
	it := inboxGroupStateTestItem(h, "event-after-own-send", true)
	it.Handling.State = record.HandlingWaiting
	it.Agent.SentOf = "m9" // the previous, incoming position Persona answered
	report := inboxGroupStateReport(it, false, connector.DoneReplied)

	rest, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
	if len(inboxGroupStateSelfReplies(it)) != 1 || it.Handling.State != record.HandlingLooking {
		t.Fatalf("the user's reply was not recorded: %+v / %+v", it.Chain, it.Handling)
	}
}

// A row that cannot be written gives the item back what it held, and the next round (the connector hands the state
// again) applies it once.
func TestInboxGroupStateSaveFailureIsUndoneAndRetried(t *testing.T) {
	h := inboxGroupStateTestHub(t, false)
	it := inboxGroupStateTestItem(h, "event-save-fails", false)
	beforeChain := len(it.Chain)
	report := inboxGroupStateReport(it, false, connector.DoneReplied)
	src := inboxGroupStateTestSource()
	src.Things = []connector.InboxThing{report}
	round := assistantwire.InboxRound{Epoch: "state-save-fails", Seq: 1, Round: roundPoll,
		Names: map[string]string{src.ID: src.Name}, Sources: []assistantwire.InboxSource{src}}

	inboxWriteFails(h.st, true)
	if err := h.Service.InboxCollected(context.Background(), round); err != nil {
		t.Fatalf("InboxCollected: %v", err)
	}
	h.Service.inbox.Hold()
	open, doneBy, chain := it.Open(), it.DoneBy, len(it.Chain)
	h.Service.inbox.Release()
	if !open || doneBy != "" || chain != beforeChain {
		t.Fatalf("a failed save was left in memory: open=%v done_by=%q chain=%d/%d", open, doneBy, chain, beforeChain)
	}

	inboxWriteFails(h.st, false)
	round.Seq = 2
	if err := h.Service.InboxCollected(context.Background(), round); err != nil {
		t.Fatalf("InboxCollected: %v", err)
	}
	h.Service.inbox.Hold()
	open, doneBy = it.Open(), it.DoneBy
	replies := len(inboxGroupStateSelfReplies(it))
	h.Service.inbox.Release()
	if open || doneBy != connector.DoneReplied || replies != 1 {
		t.Fatalf("the retried state was not applied once: open=%v done_by=%q replies=%d", open, doneBy, replies)
	}
	if !h.st.saved(it.ID) {
		t.Fatal("the retried state was not saved")
	}
}

// A reply from a notification (read false, replied true), then the chat is opened: the read report at the same position
// must not queue a second note that says the owner did not reply here. The conversation gets one story.
func TestInboxGroupStateReadAfterRepliedDoesNotRepeatTheNote(t *testing.T) {
	h := inboxGroupStateTestHub(t, true)
	h.f.hello.Owner = "示例用户"
	it := inboxGroupStateTestItem(h, "event-replied-then-read", true)
	replied := inboxGroupStateReport(it, false, connector.DoneReplied)
	read := inboxGroupStateReport(it, true, "")
	if _, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{replied}); len(changed) != 1 {
		t.Fatalf("the reply was not applied: %+v", changed)
	}
	handling := it.Handling.State
	_, _ = h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{read})
	h.Service.deliverPending(context.Background())
	notes := notesOf(h.f, "session-1")
	if len(notes) != 1 || strings.Contains(notes[0], "看过这件事的最新消息") {
		t.Fatalf("the conversation got both stories: %q", notes)
	}
	if it.Handling.State != handling || it.Agent.Wake {
		t.Fatalf("the read moved the event again: handling=%+v agent=%+v", it.Handling, it.Agent)
	}
	if len(inboxGroupStateSelfReplies(it)) != 1 {
		t.Fatalf("self_replied entries = %+v", it.Chain)
	}
}

// After Persona sends a confirmed reply the chat is no longer unread, so the connector reports the event read at the
// same position (its own rule). That is not the owner reading in the source: Read is set, but the event keeps waiting
// on the other side, with no self_read note and no wake.
func TestInboxGroupStateOwnSendReadIsNotTheOwnersRead(t *testing.T) {
	h := inboxGroupStateTestHub(t, true)
	h.f.hello.Owner = "示例用户"
	it := inboxGroupStateTestItem(h, "event-own-send-read", true)
	it.Handling.State = record.HandlingWaiting
	it.Agent.SentOf = it.Last
	report := inboxGroupStateReport(it, true, "")

	_, _ = h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
	h.Service.deliverPending(context.Background())
	if !it.Read {
		t.Fatalf("the read of Persona's own reply was not recorded: %+v", it)
	}
	if it.Handling.State != record.HandlingWaiting || it.Agent.Wake || len(it.Agent.Pending) != 0 {
		t.Fatalf("the waiting event was woken and moved: handling=%+v agent=%+v", it.Handling, it.Agent)
	}
	if notes := notesOf(h.f, "session-1"); len(notes) != 0 {
		t.Fatalf("the conversation was told the owner read it: %q", notes)
	}
}

func wakeSlotsStateTestConnectorItem(h *inboxHub, id, session string) *record.InboxItem {
	it := inboxGroupStateTestItem(h, id, true)
	h.Service.inbox.Hold()
	it.Agent.SessionID = session
	it.Agent.Pending = nil
	it.Agent.Wake = false
	it.Agent.Back = ""
	it.Agent.StartedAt = nil
	it.Handling.SessionID = session
	it.SetHandling(record.HandlingDone, "", time.Now().UTC())
	h.Service.inbox.Release()
	return it
}

func wakeSlotsStateTestCollect(t *testing.T, s *Service, it *record.InboxItem, read bool, done string) {
	t.Helper()
	src := inboxGroupStateTestSource()
	src.Things = []connector.InboxThing{inboxGroupStateReport(it, read, done)}
	if err := s.InboxCollected(context.Background(), assistantwire.InboxRound{Sources: []assistantwire.InboxSource{src}}); err != nil {
		t.Fatalf("collect the source state: %v", err)
	}
}

func wakeSlotsStateTestHandling(s *Service, it *record.InboxItem) (state string, wake bool, back string) {
	s.inbox.Hold()
	defer s.inbox.Release()
	if it.Handling != nil {
		state = it.Handling.State
	}
	if it.Agent != nil {
		wake, back = it.Agent.Wake, it.Agent.Back
	}
	return state, wake, back
}

func wakeSlotsStateTestPending(t *testing.T, s *Service, it *record.InboxItem) record.InboxNote {
	t.Helper()
	s.inbox.Hold()
	defer s.inbox.Release()
	if it.Agent == nil || len(it.Agent.Pending) != 1 {
		t.Fatalf("pending notes for %s = %+v, want exactly one", it.ID, it.Agent)
	}
	return it.Agent.Pending[0]
}

func wakeSlotsStateTestNoPending(t *testing.T, s *Service, it *record.InboxItem) {
	t.Helper()
	s.inbox.Hold()
	defer s.inbox.Release()
	if it.Agent != nil && len(it.Agent.Pending) != 0 {
		t.Fatalf("pending notes for %s after delivery = %+v, want none", it.ID, it.Agent.Pending)
	}
}

func wakeSlotsStateTestReload(t *testing.T, h *inboxHub) *Service {
	t.Helper()
	reloaded := New(Options{Hub: h.f, Store: func() Store { return h.st }, Logf: testLogf(t)})
	if err := reloaded.inboxReady(context.Background()); err != nil {
		t.Fatalf("reload the inbox: %v", err)
	}
	return reloaded
}

func wakeSlotsStateTestItem(t *testing.T, s *Service, id string) *record.InboxItem {
	t.Helper()
	s.inbox.Hold()
	defer s.inbox.Release()
	it := s.inbox.look().Items()[id]
	if it == nil {
		t.Fatalf("%s was lost on reload", id)
	}
	return it
}

func wakeSlotsStateTestRelease(t *testing.T, s *Service, it *record.InboxItem) {
	t.Helper()
	s.inbox.Hold()
	it.ResumeWaiting(time.Now().UTC())
	s.inbox.Release()
	if failed := s.inbox.Save(context.Background(), s.inbox.inboxRefs([]*record.InboxItem{it})); failed[it.ID] {
		t.Fatalf("save the released conversation for %s", it.ID)
	}
}

func wakeSlotsStateTestRequireOnlySend(t *testing.T, h *inboxHub, count int, session, text string) {
	t.Helper()
	sent := h.f.sentToAgents()
	if len(sent) != count {
		t.Fatalf("session sends = %d, want %d: %v", len(sent), count, sent)
	}
	last := sent[len(sent)-1]
	if !strings.HasPrefix(last, session+": ") {
		t.Fatalf("the latest send went to the wrong conversation: %q, want %s", last, session)
	}
	if text != "" && inboxTestNotificationText(last) != session+": "+text {
		t.Fatalf("the deferred notification changed:\nwant %s: %s\n got %s", session, text, last)
	}
}

// A connector report collected during a handoff pass competes with that pass's due follow-up for the same slot. Both
// replied and read retain their source-state records and their complete notification while deferred, including on reload.
func TestInboxWakeSlotsStateConnectorAndScheduledCheckCompete(t *testing.T) {
	for _, tc := range []struct {
		name          string
		read          bool
		done          string
		note          string
		deferredState string
	}{
		{name: "replied", done: connector.DoneReplied, note: prompts.NoteSelfReplied, deferredState: record.HandlingWaiting},
		{name: "read", read: true, note: prompts.NoteSelfRead, deferredState: record.HandlingDone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h, due, _ := followCheckHub(t, 0)
			h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled, c.Agent.Concurrency = true, 1 })
			reported := wakeSlotsStateTestConnectorItem(h, "state-"+tc.name, "state-session-"+tc.name)
			beforeChain := len(reported.Chain)
			if failed := h.Service.inbox.Save(ctx, h.Service.inbox.inboxRefs([]*record.InboxItem{due, reported})); len(failed) != 0 {
				t.Fatalf("save the fixtures: %v", failed)
			}

			h.Service.inbox.passHook = func() {
				h.Service.inbox.passHook = nil
				wakeSlotsStateTestCollect(t, h.Service, reported, tc.read, tc.done)
			}
			h.Service.handPass(ctx)

			if f := followOf(h, due); f == nil || f.Checks != 1 || f.CheckAt != nil {
				t.Fatalf("the due follow-up did not take the pass's slot: %+v", f)
			}
			state, _, _ := wakeSlotsStateTestHandling(h.Service, reported)
			if state != tc.deferredState {
				t.Fatalf("connector wake at full capacity has handling %q, want deferred %q", state, tc.deferredState)
			}
			note := wakeSlotsStateTestPending(t, h.Service, reported)
			wantText := ""
			if tc.done == connector.DoneReplied {
				wantText = inboxGroupStateAt.In(h.Service.location(ctx)).Format("2006-01-02 15:04")
				entries := inboxGroupStateSelfReplies(reported)
				if len(entries) != 1 || entries[0].Link == nil || entries[0].Link.Position != reported.Last {
					t.Fatalf("deferred reply chain = %+v, want one source-position record", entries)
				}
			} else {
				if !reported.Read || len(reported.Chain) != beforeChain {
					t.Fatalf("deferred read changed the chain or was not recorded: read=%v chain=%+v", reported.Read, reported.Chain)
				}
			}
			if note.Name != tc.note || note.Text != wantText {
				t.Fatalf("deferred notification = %+v, want %s with text %q", note, tc.note, wantText)
			}
			if got := h.f.sentToAgents(); len(got) != 1 || !strings.HasPrefix(got[0], "s1: ") {
				t.Fatalf("a connector wake shared the slot instead of waiting: %v", got)
			}
			if !h.st.saved(reported.ID) {
				t.Fatal("the deferred connector state was not persisted")
			}

			// Repeating an undelivered report must not duplicate its chain record or notification.
			wakeSlotsStateTestCollect(t, h.Service, reported, tc.read, tc.done)
			if again := wakeSlotsStateTestPending(t, h.Service, reported); again != note {
				t.Fatalf("repeated report changed the pending notification: before %+v, after %+v", note, again)
			}
			if len(reported.Chain) != beforeChain && tc.read || len(inboxGroupStateSelfReplies(reported)) != 1 && !tc.read {
				t.Fatalf("repeated report duplicated the chain: %+v", reported.Chain)
			}

			reloaded := wakeSlotsStateTestReload(t, h)
			dueReloaded := wakeSlotsStateTestItem(t, reloaded, due.ID)
			reportedReloaded := wakeSlotsStateTestItem(t, reloaded, reported.ID)
			state, _, _ = wakeSlotsStateTestHandling(reloaded, reportedReloaded)
			if state != tc.deferredState {
				t.Fatalf("deferred handling after reload = %q, want %q", state, tc.deferredState)
			}
			if kept := wakeSlotsStateTestPending(t, reloaded, reportedReloaded); kept != note {
				t.Fatalf("notification changed on reload: before %+v, after %+v", note, kept)
			}

			wakeSlotsStateTestRelease(t, reloaded, dueReloaded)
			wantNotification := renderNote(note, reloaded.owner(ctx))
			reloaded.handPass(ctx)

			state, wake, _ := wakeSlotsStateTestHandling(reloaded, reportedReloaded)
			if state != record.HandlingLooking || wake {
				t.Fatalf("admitted connector wake after reload: handling %q, wake %v", state, wake)
			}
			wakeSlotsStateTestNoPending(t, reloaded, reportedReloaded)
			wakeSlotsStateTestRequireOnlySend(t, h, 2, reported.Agent.SessionID, wantNotification)
			if tc.read && len(reportedReloaded.Chain) != beforeChain {
				t.Fatalf("read admission added a chain entry: %+v", reportedReloaded.Chain)
			}
			if !tc.read && len(inboxGroupStateSelfReplies(reportedReloaded)) != 1 {
				t.Fatalf("reply admission duplicated its chain entry: %+v", reportedReloaded.Chain)
			}

			// The source may repeat its report after delivery too; it is still the same read or reply.
			wakeSlotsStateTestCollect(t, reloaded, reportedReloaded, tc.read, tc.done)
			reloaded.handPass(ctx)
			if got := len(h.f.sentToAgents()); got != 2 {
				t.Fatalf("the delivered source state woke the conversation again: %d sends", got)
			}
		})
	}
}

// Deferred programmatic wakes retain their arrival order rather than map or item-id order. A restart does not lose
// their records or notifications, and each newly free slot admits exactly the oldest waiting wake.
func TestInboxWakeSlotsStateDeferredWakesPersistFIFO(t *testing.T) {
	ctx := context.Background()
	h := agentHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled, c.Agent.Concurrency = true, 1 })
	now := time.Now().UTC()
	busy := actionItem("busy-looking", now)
	busy.Agent = &record.InboxAgent{State: record.AgentRunning, MachineID: "server", SessionID: "busy-session", Of: busy.Last}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[busy.ID] = busy
	busy.SetHandling(record.HandlingLooking, "", now)
	h.Service.inbox.Release()
	// The lexically later item arrives first, so sorting deferred items by id cannot accidentally satisfy FIFO.
	first := wakeSlotsStateTestConnectorItem(h, "z-first-replied", "z-first-session")
	second := wakeSlotsStateTestConnectorItem(h, "a-second-read", "a-second-session")
	if failed := h.Service.inbox.Save(ctx, h.Service.inbox.inboxRefs([]*record.InboxItem{busy, first, second})); len(failed) != 0 {
		t.Fatalf("save the fixtures: %v", failed)
	}

	wakeSlotsStateTestCollect(t, h.Service, first, false, connector.DoneReplied)
	// Keep the persisted wake timestamps distinct as well as the collection order: the second wake is collected only
	// once the clock has passed the first one's, which is at once where the clock reads finer than a collection.
	h.Service.inbox.Hold()
	firstAt := first.Agent.DeferredAt
	h.Service.inbox.Release()
	if firstAt == nil {
		t.Fatal("the first wake was not deferred at full capacity")
	}
	waitUntil(t, func() bool { return time.Now().After(*firstAt) })
	wakeSlotsStateTestCollect(t, h.Service, second, true, "")
	h.Service.handPass(ctx)

	if got := h.f.sentToAgents(); len(got) != 0 {
		t.Fatalf("deferred wakes were delivered at full capacity: %v", got)
	}
	firstNote := wakeSlotsStateTestPending(t, h.Service, first)
	secondNote := wakeSlotsStateTestPending(t, h.Service, second)
	if firstNote.Name != prompts.NoteSelfReplied || secondNote.Name != prompts.NoteSelfRead {
		t.Fatalf("deferred notes = %+v / %+v", firstNote, secondNote)
	}
	if state, _, _ := wakeSlotsStateTestHandling(h.Service, first); state != record.HandlingWaiting {
		t.Fatalf("first deferred reply has handling %q, want waiting", state)
	}
	if state, _, _ := wakeSlotsStateTestHandling(h.Service, second); state != record.HandlingDone {
		t.Fatalf("second deferred read has handling %q, want done", state)
	}
	if len(inboxGroupStateSelfReplies(first)) != 1 || !second.Read {
		t.Fatalf("deferred source records were lost: first chain %+v, second read %v", first.Chain, second.Read)
	}
	secondChain := len(second.Chain)

	// Polls keep repeating both states while they wait. Reverse their order to prove idempotence is per item.
	wakeSlotsStateTestCollect(t, h.Service, second, true, "")
	wakeSlotsStateTestCollect(t, h.Service, first, false, connector.DoneReplied)
	if got := wakeSlotsStateTestPending(t, h.Service, first); got != firstNote {
		t.Fatalf("first pending note changed on a repeated report: %+v", got)
	}
	if got := wakeSlotsStateTestPending(t, h.Service, second); got != secondNote {
		t.Fatalf("second pending note changed on a repeated report: %+v", got)
	}
	if len(inboxGroupStateSelfReplies(first)) != 1 || len(second.Chain) != secondChain {
		t.Fatalf("repeated deferred reports duplicated chain records: %+v / %+v", first.Chain, second.Chain)
	}

	reloaded := wakeSlotsStateTestReload(t, h)
	busyReloaded := wakeSlotsStateTestItem(t, reloaded, busy.ID)
	firstReloaded := wakeSlotsStateTestItem(t, reloaded, first.ID)
	secondReloaded := wakeSlotsStateTestItem(t, reloaded, second.ID)
	if got := wakeSlotsStateTestPending(t, reloaded, firstReloaded); got != firstNote {
		t.Fatalf("first notification changed on reload: %+v", got)
	}
	if got := wakeSlotsStateTestPending(t, reloaded, secondReloaded); got != secondNote {
		t.Fatalf("second notification changed on reload: %+v", got)
	}

	wakeSlotsStateTestRelease(t, reloaded, busyReloaded)
	firstNotification := renderNote(firstNote, reloaded.owner(ctx))
	reloaded.handPass(ctx)
	if state, wake, _ := wakeSlotsStateTestHandling(reloaded, firstReloaded); state != record.HandlingLooking || wake {
		t.Fatalf("oldest deferred wake after reload: handling %q, wake %v", state, wake)
	}
	if state, _, _ := wakeSlotsStateTestHandling(reloaded, secondReloaded); state != record.HandlingDone {
		t.Fatalf("younger wake was admitted beside the oldest: handling %q", state)
	}
	wakeSlotsStateTestNoPending(t, reloaded, firstReloaded)
	wakeSlotsStateTestRequireOnlySend(t, h, 1, first.Agent.SessionID, firstNotification)
	if got := wakeSlotsStateTestPending(t, reloaded, secondReloaded); got != secondNote {
		t.Fatalf("younger notification was lost while waiting: %+v", got)
	}

	wakeSlotsStateTestRelease(t, reloaded, firstReloaded)
	secondNotification := renderNote(secondNote, reloaded.owner(ctx))
	reloaded.handPass(ctx)
	if state, wake, _ := wakeSlotsStateTestHandling(reloaded, secondReloaded); state != record.HandlingLooking || wake {
		t.Fatalf("second deferred wake: handling %q, wake %v", state, wake)
	}
	wakeSlotsStateTestNoPending(t, reloaded, secondReloaded)
	wakeSlotsStateTestRequireOnlySend(t, h, 2, second.Agent.SessionID, secondNotification)
	if len(inboxGroupStateSelfReplies(firstReloaded)) != 1 || len(secondReloaded.Chain) != secondChain {
		t.Fatalf("admission duplicated source records: %+v / %+v", firstReloaded.Chain, secondReloaded.Chain)
	}

	wakeSlotsStateTestCollect(t, reloaded, firstReloaded, false, connector.DoneReplied)
	wakeSlotsStateTestCollect(t, reloaded, secondReloaded, true, "")
	reloaded.handPass(ctx)
	if got := len(h.f.sentToAgents()); got != 2 {
		t.Fatalf("repeated reports duplicated delivered wakes: %d sends", got)
	}
}
