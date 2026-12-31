//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	inboxGroupStateWakeWho  = "Example teammate"
	inboxGroupStateWakeNext = "Wait for the synthetic confirmation"
)

// inboxGroupStateWakeApplyReplied starts with an existing wait and a reply suggestion that the owner's source reply
// supersedes. It checks the common B-13 record, follow-up reset, suggestion cleanup and same-position idempotence.
func inboxGroupStateWakeApplyReplied(t *testing.T, h *inboxHub, it *record.InboxItem, initialState string) {
	t.Helper()
	setSettings(t, h.Service, func(v *Settings) { v.Zone = timezone.Named("UTC") })
	h.Service.inbox.Hold()
	oldCheck := time.Now().UTC().Add(time.Hour)
	it.Follow = &InboxFollow{Who: inboxGroupStateWakeWho, Next: inboxGroupStateWakeNext, CheckAt: &oldCheck, Checks: 2, Due: true}
	it.Suggestion = &record.InboxSuggestion{Version: 1, Kind: record.SuggestReply, Text: "Superseded synthetic reply",
		Note: "Old synthetic note", Changes: []DocChange{{Ref: "doc-1", Field: "status", Value: "old"}}, At: time.Now().UTC()}
	it.SuggestSeq = 1
	it.SetHandling(initialState, "", time.Now())
	before := inboxGroupStateContentOf(it)
	h.Service.inbox.Release()

	report := inboxGroupStateReport(it, false, connector.DoneReplied)
	rest, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
	entries := inboxGroupStateSelfReplies(it)
	if len(entries) != 1 || entries[0].Via != it.Source || entries[0].Link == nil ||
		entries[0].Link.Type != record.LinkSource || entries[0].Link.Position != it.Last {
		t.Fatalf("self_replied entries = %+v, want one source-linked entry at %s", entries, it.Last)
	}
	if !it.Open() {
		t.Fatalf("a processing conversation's source reply filed the item: %+v", it)
	}
	f := followOf(h, it)
	if f == nil || f.Who != inboxGroupStateWakeWho || f.Next != inboxGroupStateWakeNext || f.Checks != 0 || f.Due {
		t.Fatalf("follow after source reply = %+v, want preserved who/next and reset checks", f)
	}
	wantCheckIn(t, h, it, inboxFollowDefault, "source reply's default follow")
	h.Service.inbox.Hold()
	suggestion := record.CurrentSuggestion(it)
	draft, note, changes := it.Agent.Draft, it.Agent.Note, len(it.Agent.Changes)
	pending := len(it.Agent.Pending)
	h.Service.inbox.Release()
	if suggestion != nil || draft != "" || note != "" || changes != 0 {
		t.Fatalf("the source reply left its superseded suggestion: suggestion=%+v draft=%q note=%q changes=%d",
			suggestion, draft, note, changes)
	}
	assertInboxGroupStateContent(t, before, it)

	// Repeating the same source position is not another owner reply and does not queue another note.
	rest, changed = h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateIgnored(t, rest, changed)
	h.Service.inbox.Hold()
	pendingAfter := len(it.Agent.Pending)
	h.Service.inbox.Release()
	if len(inboxGroupStateSelfReplies(it)) != 1 || pendingAfter != pending {
		t.Fatalf("repeated source reply was not idempotent: chain=%+v pending %d -> %d", it.Chain, pending, pendingAfter)
	}
	assertInboxGroupStateContent(t, before, it)
}

// inboxGroupStateWakeOrdinaryReplied applies replied to an ordinary processing conversation. While its wake is
// undelivered the item may be looking; Back must remember that an empty turn returns to waiting.
func inboxGroupStateWakeOrdinaryReplied(t *testing.T, twinEnabled bool) (*inboxHub, *record.InboxItem) {
	t.Helper()
	h := inboxGroupStateTestHub(t, twinEnabled)
	it := inboxGroupStateTestItem(h, "event-wake-ordinary", true)
	inboxGroupStateWakeApplyReplied(t, h, it, record.HandlingDone)
	state, wake, back := handlingNow(h, it)
	if twinEnabled {
		if state != record.HandlingLooking && state != record.HandlingWaiting || !wake || back != record.HandlingWaiting {
			t.Fatalf("after source reply: handling %q, wake %v, back %q; want a wake that restores waiting", state, wake, back)
		}
		requireInboxGroupStatePending(t, it, prompts.NoteSelfReplied, "2026-11-13 06:30")
	} else {
		if state != record.HandlingWaiting || wake || back != "" {
			t.Fatalf("disabled twin after source reply: handling %q, wake %v, back %q; want waiting only", state, wake, back)
		}
		h.Service.inbox.Hold()
		pending := len(it.Agent.Pending)
		h.Service.inbox.Release()
		if pending != 0 {
			t.Fatalf("disabled twin queued %d notes, want none", pending)
		}
	}
	return h, it
}

func TestInboxGroupStateWakeRepliedRestoresWaiting(t *testing.T) {
	t.Run("recap only", func(t *testing.T) {
		h, it := inboxGroupStateWakeOrdinaryReplied(t, true)
		h.Service.deliverPending(context.Background())
		if _, _, err := h.Service.suggest(context.Background(), "session-1", assist.SuggestIn{Recap: "Synthetic recap without an outcome", ProcessingTurn: inboxTestProcessingTurn(h, "session-1")}); err != nil {
			t.Fatal(err)
		}
		state, wake, _ := handlingNow(h, it)
		if state != record.HandlingWaiting || wake {
			t.Fatalf("recap-only turn: handling %q, wake %v; want waiting", state, wake)
		}
		wantCheckIn(t, h, it, inboxFollowDefault, "recap-only source-reply turn")
		followCheckNoFailure(t, h, it)
	})

	t.Run("conclusion done files", func(t *testing.T) {
		h, it := inboxGroupStateWakeOrdinaryReplied(t, true)
		h.Service.deliverPending(context.Background())
		in := assist.SuggestIn{Kind: SuggestConclusion, Text: "Synthetic conclusion", Outcome: "done"}
		in.ProcessingTurn = inboxTestProcessingTurn(h, "session-1")
		if _, _, err := h.Service.suggest(context.Background(), "session-1", in); err != nil {
			t.Fatal(err)
		}
		h.Service.inbox.Hold()
		open, doneAt, doneBy := it.Open(), it.DoneAt, it.DoneBy
		h.Service.inbox.Release()
		if open || doneAt == nil || doneBy != doneByManager {
			t.Fatalf("conclusion done: open=%v done_at=%v done_by=%q, want manager filing", open, doneAt, doneBy)
		}
	})

	for _, tc := range []struct {
		name           string
		timeoutMinutes int
		age            time.Duration
		status         string
	}{
		{name: "timeout", timeoutMinutes: 1, age: 2 * time.Minute, status: proto.StatusWorking},
		{name: "no draft", timeoutMinutes: 15, age: 2 * time.Minute, status: proto.StatusIdle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, it := inboxGroupStateWakeOrdinaryReplied(t, true)
			ctx := context.Background()
			h.Service.deliverPending(ctx)
			started := time.Now().Add(-tc.age)
			h.Service.inbox.Hold()
			it.Agent.StartedAt = &started
			h.Service.inbox.Release()
			h.f.setSessions("server", proto.Session{SessionID: "session-1", Status: tc.status})

			h.Service.sweepInboxAgents(ctx, InboxAgentConfig{Enabled: true, TimeoutMinutes: tc.timeoutMinutes}, time.Now())

			state, wake, _ := handlingNow(h, it)
			if state != record.HandlingWaiting || wake {
				t.Fatalf("%s restoration: handling %q, wake %v; want waiting", tc.name, state, wake)
			}
			wantCheckIn(t, h, it, inboxFollowDefault, tc.name+" source-reply restoration")
			followCheckNoFailure(t, h, it)
		})
	}

	t.Run("twin disabled only waits", func(t *testing.T) {
		h, _ := inboxGroupStateWakeOrdinaryReplied(t, false)
		h.Service.deliverPending(context.Background())
		if notes := notesOf(h.f, "session-1"); len(notes) != 0 {
			t.Fatalf("disabled twin delivered notes: %q", notes)
		}
	})
}

func TestInboxGroupStateWakeRepliedKeepsAgentAndReportsStop(t *testing.T) {
	ctx := context.Background()
	h := inboxGroupStateTestHub(t, true)
	h.Service.inbox.handing.Lock()
	t.Cleanup(h.Service.inbox.handing.Unlock)
	it := inboxGroupStateTestItem(h, "event-wake-agent", true)
	h.Service.inboxAgentStarted(ctx, "session-1", "server", "agent-session", "synthetic Agent task")
	inboxGroupStateWakeApplyReplied(t, h, it, record.HandlingAgent)

	state, wake, back := handlingNow(h, it)
	if state != record.HandlingAgent || !wake || back != record.HandlingAgent {
		t.Fatalf("source reply while an Agent works: handling %q, wake %v, back %q; want agent preserved", state, wake, back)
	}
	requireInboxGroupStatePending(t, it, prompts.NoteSelfReplied, "2026-11-13 06:30")

	// The existing stopped-Agent path still records the same stop and hands the matter back to the conversation.
	h.f.setSessions("server",
		proto.Session{SessionID: "session-1", Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: "agent-session", Status: proto.StatusIdle,
			LastText: "Synthetic Agent result", UpdatedAt: time.Now().UTC()})
	h.Service.inboxAgentTurnSettled(ctx, "server", "agent-session")
	if got := inboxAgentStoppedCount(it); got != 1 {
		t.Fatalf("Agent stops after source reply = %d, want one", got)
	}
	stop := latestInboxAgentStop(t, it)
	if stop.Detail != "Synthetic Agent result" || stop.Link == nil || stop.Link.SessionID != "agent-session" {
		t.Fatalf("Agent stop entry = %+v", stop)
	}
	if state, _, _ := handlingNow(h, it); state != record.HandlingLooking {
		t.Fatalf("handling after the Agent stop = %q, want looking", state)
	}

	// A recap-only answer to the stop notice must not resume the stopped Agent.
	h.Service.deliverPending(ctx)
	if _, _, err := h.Service.suggest(ctx, "session-1", assist.SuggestIn{ProcessingTurn: inboxTestProcessingTurn(h, "session-1"), Recap: "Synthetic recap after the Agent stopped"}); err != nil {
		t.Fatal(err)
	}
	if state, wake, back := handlingNow(h, it); state == record.HandlingAgent {
		t.Fatalf("recap-only response to the Agent-stop notice resumed the stopped Agent: handling %q, wake %v, back %q", state, wake, back)
	}
}

func TestInboxGroupStateWakeReadOnlyRecordsWaitingOrAgent(t *testing.T) {
	for _, state := range []string{record.HandlingWaiting, record.HandlingAgent} {
		t.Run(state, func(t *testing.T) {
			h := inboxGroupStateTestHub(t, true)
			it := inboxGroupStateTestItem(h, "event-read-"+state, true)
			at := time.Now().UTC().Add(time.Hour)
			h.Service.inbox.Hold()
			it.Follow = &InboxFollow{Who: inboxGroupStateWakeWho, Next: inboxGroupStateWakeNext, CheckAt: &at, Checks: 2, Due: true}
			it.SetHandling(state, "", time.Now())
			before := rawJSON(it)
			h.Service.inbox.Release()

			report := inboxGroupStateReport(it, true, "")
			rest, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
			requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
			var want record.InboxItem
			if err := json.Unmarshal(before, &want); err != nil {
				t.Fatal(err)
			}
			want.Read = true
			if got := string(rawJSON(it)); got != string(rawJSON(&want)) {
				t.Fatalf("read changed more than Read:\nwant %s\n got %s", rawJSON(&want), got)
			}
			h.Service.deliverPending(context.Background())
			if notes := notesOf(h.f, "session-1"); len(notes) != 0 {
				t.Fatalf("read in %q delivered notes: %q", state, notes)
			}
		})
	}
}

func TestInboxGroupStateWakeReadStillWakesOtherHandling(t *testing.T) {
	h := inboxGroupStateTestHub(t, true)
	it := inboxGroupStateTestItem(h, "event-read-ordinary", true)
	beforeChain := len(it.Chain)
	report := inboxGroupStateReport(it, true, "")
	rest, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
	state, wake, back := handlingNow(h, it)
	if !it.Read || state != record.HandlingLooking || !wake || back != record.HandlingDone {
		t.Fatalf("ordinary read: read=%v handling=%q wake=%v back=%q", it.Read, state, wake, back)
	}
	requireInboxGroupStatePending(t, it, prompts.NoteSelfRead, "")
	if len(it.Chain) != beforeChain {
		t.Fatalf("ordinary read added a chain entry: %+v", it.Chain)
	}

	rest, changed = h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateIgnored(t, rest, changed)
	requireInboxGroupStatePending(t, it, prompts.NoteSelfRead, "")
}

// inboxGroupStateWakeConnector lets the direct-reply regression use the real POST /reply path for a grouped event.
type inboxGroupStateWakeConnector struct {
	got []connector.InboxReply
}

func (*inboxGroupStateWakeConnector) ID() string   { return inboxGroupStateSource }
func (*inboxGroupStateWakeConnector) Name() string { return "Example chat" }
func (*inboxGroupStateWakeConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapInbox}, Kinds: []string{KindGroup}}
}
func (*inboxGroupStateWakeConnector) Collect(context.Context) ([]connector.InboxThing, error) {
	return nil, nil
}
func (c *inboxGroupStateWakeConnector) Reply(_ context.Context, r connector.InboxReply) error {
	c.got = append(c.got, r)
	return nil
}

func TestInboxGroupStateWakeDirectReplyThenSourceReports(t *testing.T) {
	ctx := context.Background()
	h := inboxGroupStateTestHub(t, true)
	h.Service.inbox.handing.Lock()
	t.Cleanup(h.Service.inbox.handing.Unlock)
	conn := &inboxGroupStateWakeConnector{}
	h.addConnector(conn, true)
	it := inboxGroupStateTestItem(h, "event-direct-reply", true)
	it.Connector = &InboxConnector{Thread: inboxGroupStateThread, CanReply: true}

	code, out := inboxCall(t, h.routes(), "POST", "/api/v1/inbox/"+it.ID+"/reply", `{"text":"Synthetic direct reply"}`)
	if code != 200 || out["done_at"] != nil {
		t.Fatalf("direct reply: %d %v", code, out)
	}
	if len(conn.got) != 1 || conn.got[0].Text != "Synthetic direct reply" || conn.got[0].Last != it.Last {
		t.Fatalf("direct reply sends = %+v", conn.got)
	}
	toldConv(t, h, "Synthetic direct reply")
	h.Service.deliverPending(ctx) // finish the non-waking NoteSent before observing the source reports
	state, wake, back := handlingNow(h, it)
	if state != record.HandlingWaiting || wake || back != "" || it.Agent.SentOf != it.Last {
		t.Fatalf("after direct reply: handling=%q wake=%v back=%q sent_of=%q last=%q", state, wake, back, it.Agent.SentOf, it.Last)
	}
	h.Service.inbox.Hold()
	if len(it.Agent.Pending) != 0 {
		t.Fatalf("direct reply left %d pending notes after delivery", len(it.Agent.Pending))
	}
	before := rawJSON(it)
	h.Service.inbox.Release()
	baselineNotes := len(notesOf(h.f, "session-1"))

	// The source's replied is the message Persona just sent, not another reply by the owner.
	replied := inboxGroupStateReport(it, false, connector.DoneReplied)
	rest, changed := h.Service.inbox.sources.ApplyGroupStates(ctx, inboxGroupStateTestSource(), []connector.InboxThing{replied})
	requireInboxGroupStateIgnored(t, rest, changed)
	if got := string(rawJSON(it)); got != string(before) {
		t.Fatalf("Persona's own source reply changed the waiting item:\nwant %s\n got %s", before, got)
	}

	// Its read marker at the same position changes Read only.
	read := inboxGroupStateReport(it, true, "")
	rest, changed = h.Service.inbox.sources.ApplyGroupStates(ctx, inboxGroupStateTestSource(), []connector.InboxThing{read})
	requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
	var want record.InboxItem
	if err := json.Unmarshal(before, &want); err != nil {
		t.Fatal(err)
	}
	want.Read = true
	if got := string(rawJSON(it)); got != string(rawJSON(&want)) {
		t.Fatalf("read after Persona's own reply changed more than Read:\nwant %s\n got %s", rawJSON(&want), got)
	}
	if len(inboxGroupStateSelfReplies(it)) != 0 {
		t.Fatalf("Persona's own reply recorded self_replied: %+v", it.Chain)
	}
	h.Service.deliverPending(ctx)
	if got := len(notesOf(h.f, "session-1")); got != baselineNotes {
		t.Fatalf("source reports delivered new notes: %d -> %d", baselineNotes, got)
	}
}

func TestInboxGroupStateWakeRepliedRejectsStaleLast(t *testing.T) {
	h := inboxGroupStateTestHub(t, true)
	it := inboxGroupStateTestItem(h, "event-stale-wake", true)
	at := time.Now().UTC().Add(time.Hour)
	h.Service.inbox.Hold()
	it.Follow = &InboxFollow{Who: inboxGroupStateWakeWho, Next: inboxGroupStateWakeNext, CheckAt: &at, Checks: 2, Due: true}
	it.Suggestion = &record.InboxSuggestion{Version: 1, Kind: record.SuggestReply, Text: "Keep this synthetic suggestion", At: time.Now().UTC()}
	it.SetHandling(record.HandlingDone, "", time.Now())
	before := rawJSON(it)
	h.Service.inbox.Release()
	report := inboxGroupStateReport(it, false, connector.DoneReplied)
	report.Last = "m9"

	rest, changed := h.Service.inbox.sources.ApplyGroupStates(context.Background(), inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateIgnored(t, rest, changed)
	if got := string(rawJSON(it)); got != string(before) {
		t.Fatalf("stale replied changed the item:\nwant %s\n got %s", before, got)
	}
}

// inboxGroupStateWakeBlockingSessionHub holds one session lookup outside the fake's lock, so a test can deliver a new
// source reply while an older no-draft sweep is deciding what to do.
type inboxGroupStateWakeBlockingSessionHub struct {
	Hub     Hub
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (h *inboxGroupStateWakeBlockingSessionHub) deviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if p.Method == DeviceSessionGet {
		h.once.Do(func() { close(h.entered) })
		select {
		case <-h.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return h.Hub.DeviceCall(ctx, p)
}

func TestInboxGroupStateWakeOldSweepDoesNotSettleNewReply(t *testing.T) {
	ctx := context.Background()
	h := inboxGroupStateTestHub(t, true)
	it := inboxGroupStateTestItem(h, "event-adversarial-stale-sweep", true)
	h.f.setSessions("server", proto.Session{SessionID: "session-1", Status: proto.StatusIdle})

	// An earlier self_read wake from done is already delivered and is old enough for the no-draft sweep.
	read := inboxGroupStateReport(it, true, "")
	rest, changed := h.Service.inbox.sources.ApplyGroupStates(ctx, inboxGroupStateTestSource(), []connector.InboxThing{read})
	requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
	h.Service.deliverPending(ctx)
	started := time.Now().Add(-2 * time.Minute)
	h.Service.inbox.Hold()
	it.Agent.StartedAt = &started
	h.Service.inbox.Release()

	blocking := &inboxGroupStateWakeBlockingSessionHub{Hub: h.f, entered: make(chan struct{}), release: make(chan struct{})}
	h.Service.hub = &hubOver{Hub: h.f, deviceCall: blocking.deviceCall}
	swept := make(chan struct{})
	go func() {
		h.Service.sweepInboxAgents(ctx, InboxAgentConfig{Enabled: true}, time.Now())
		close(swept)
	}()
	select {
	case <-blocking.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the old sweep did not reach its session lookup")
	}

	// The source reply is a newer turn in the same session and the same visible looking state, but with a new Back/start.
	replied := inboxGroupStateReport(it, false, connector.DoneReplied)
	rest, changed = h.Service.inbox.sources.ApplyGroupStates(ctx, inboxGroupStateTestSource(), []connector.InboxThing{replied})
	requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
	close(blocking.release)
	select {
	case <-swept:
	case <-time.After(5 * time.Second):
		t.Fatal("the old sweep did not finish")
	}

	state, wake, back := handlingNow(h, it)
	if state != record.HandlingLooking || !wake || back != record.HandlingWaiting {
		t.Fatalf("the old sweep settled the newer reply wake: handling %q, wake %v, back %q", state, wake, back)
	}
	followCheckNoFailure(t, h, it)

	h.Service.deliverPending(ctx)
	if _, _, err := h.Service.suggest(ctx, "session-1", assist.SuggestIn{ProcessingTurn: inboxTestProcessingTurn(h, "session-1"), Recap: "Synthetic recap after the stale sweep"}); err != nil {
		t.Fatal(err)
	}
	if state, _, _ := handlingNow(h, it); state != record.HandlingWaiting {
		t.Fatalf("the newer reply turn ended in %q, want waiting", state)
	}
}

// inboxGroupStateWakeBlockingHelloHub holds the first hello asked for once armed, outside the fake's lock. An expired
// sweep asks for it after it has copied the turn (isWorkMachine, the timeout's words) and before it settles, so a test
// can deliver a new source reply there; later hellos pass.
type inboxGroupStateWakeBlockingHelloHub struct {
	Hub     Hub
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (h *inboxGroupStateWakeBlockingHelloHub) hello(ctx context.Context) (Hello, error) {
	if h.armed.CompareAndSwap(true, false) {
		close(h.entered)
		select {
		case <-h.release:
		case <-ctx.Done():
			return Hello{}, ctx.Err()
		}
	}
	return h.Hub.Hello(ctx)
}

// The timeout branch of the same race (#8426): the old turn is past agentTimeout and its session still working, so the
// sweep times it out without asking for the session. A newer source reply in the same session and the same looking
// state, with a new Back and start, arrives after the sweep copied the old turn; the sweep must leave it alone.
func TestInboxGroupStateWakeOldTimeoutSweepDoesNotSettleNewReply(t *testing.T) {
	ctx := context.Background()
	h := inboxGroupStateTestHub(t, true)
	it := inboxGroupStateTestItem(h, "event-adversarial-stale-timeout-sweep", true)
	h.f.setSessions("server", proto.Session{SessionID: "session-1", Status: proto.StatusWorking})

	// An earlier self_read wake from done is delivered, still working and past the sweep's timeout.
	read := inboxGroupStateReport(it, true, "")
	rest, changed := h.Service.inbox.sources.ApplyGroupStates(ctx, inboxGroupStateTestSource(), []connector.InboxThing{read})
	requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
	h.Service.deliverPending(ctx)
	cfg := InboxAgentConfig{Enabled: true}
	started := time.Now().Add(-inboxreconcile.AgentTimeout(cfg.TimeoutMinutes) - time.Minute)
	h.Service.inbox.Hold()
	it.Agent.StartedAt = &started
	oldBack := it.Agent.Back
	h.Service.inbox.Release()
	if state, _, _ := handlingNow(h, it); state != record.HandlingLooking || oldBack == record.HandlingWaiting {
		t.Fatalf("setup: handling %q, back %q; want an old looking turn not from waiting", state, oldBack)
	}

	blocking := &inboxGroupStateWakeBlockingHelloHub{Hub: h.f, entered: make(chan struct{}), release: make(chan struct{})}
	blocking.armed.Store(true)
	h.Service.hub = &hubOver{Hub: h.f, hello: blocking.hello}
	swept := make(chan struct{})
	go func() {
		h.Service.sweepInboxAgents(ctx, cfg, time.Now())
		close(swept)
	}()
	select {
	case <-blocking.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the old sweep did not get past its copy of the turn")
	}

	replied := inboxGroupStateReport(it, false, connector.DoneReplied)
	rest, changed = h.Service.inbox.sources.ApplyGroupStates(ctx, inboxGroupStateTestSource(), []connector.InboxThing{replied})
	requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
	close(blocking.release)
	select {
	case <-swept:
	case <-time.After(5 * time.Second):
		t.Fatal("the old sweep did not finish")
	}

	state, wake, back := handlingNow(h, it)
	if state != record.HandlingLooking || !wake || back != record.HandlingWaiting {
		t.Fatalf("the old timeout sweep settled the newer reply wake: handling %q, wake %v, back %q", state, wake, back)
	}
	followCheckNoFailure(t, h, it)

	h.Service.deliverPending(ctx)
	if _, _, err := h.Service.suggest(ctx, "session-1", assist.SuggestIn{ProcessingTurn: inboxTestProcessingTurn(h, "session-1"), Recap: "Synthetic recap after the stale timeout sweep"}); err != nil {
		t.Fatal(err)
	}
	if state, _, _ := handlingNow(h, it); state != record.HandlingWaiting {
		t.Fatalf("the newer reply turn ended in %q, want waiting", state)
	}
}

// An instruction interrupted a waiting matter, and its turn started an Agent. The Agent's stop must not erase the
// waiting state to which that instruction's turn returns (the existing B-7 restoration rule): a recap-only answer, an
// empty turn and a timed-out turn all go back to the same four-hour wait.
func TestInboxGroupStateWakeAgentStopPreservesWaitingBack(t *testing.T) {
	for _, tc := range []struct {
		name           string
		timeoutMinutes int    // sweep rows: the turn ends without a draft, or times out
		status         string // the processing conversation's session at the sweep; empty: the turn hands in a recap
	}{
		{name: "recap"},
		{name: "no draft", timeoutMinutes: 15, status: proto.StatusIdle},
		{name: "timeout", timeoutMinutes: 1, status: proto.StatusWorking},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h, _, it := handledHub(t)
			h.Service.inbox.handing.Lock()
			t.Cleanup(h.Service.inbox.handing.Unlock)

			if _, err := suggestTool(t, h, `{"recap":"Waiting for the synthetic quote","follow":{"who":"Example teammate","next":"Wait for the quote","check_in":"4h"}}`); err != nil {
				t.Fatal(err)
			}
			if code, out := suggestionCall(t, h, it.ID, `{"version":0,"action":"instruct","text":"Investigate the synthetic request"}`); code != 200 {
				t.Fatalf("instruct: %d %v", code, out)
			}
			if state, _, back := handlingNow(h, it); state != record.HandlingLooking || back != record.HandlingWaiting {
				t.Fatalf("instruction did not remember waiting: handling %q, back %q", state, back)
			}
			h.Service.deliverPending(ctx)

			h.Service.inboxAgentStarted(ctx, "s1", "box", "s-sub", "Investigate the synthetic request")
			if state, _, back := handlingNow(h, it); state != record.HandlingAgent || back != record.HandlingWaiting {
				t.Fatalf("Agent startup changed the instruction's restoration state: handling %q, back %q", state, back)
			}
			h.f.setSessions("box", proto.Session{MachineID: "box", SessionID: "s-sub", Status: proto.StatusIdle,
				LastText: "Synthetic Agent result", UpdatedAt: time.Now().UTC()})
			h.Service.inboxAgentTurnSettled(ctx, "box", "s-sub")
			h.Service.deliverPending(ctx)
			if state, _, back := handlingNow(h, it); state != record.HandlingLooking || back != record.HandlingWaiting || inboxAgentStoppedCount(it) != 1 {
				t.Fatalf("Agent stop did not return to the processing conversation behind waiting: handling %q, back %q, stops %d",
					state, back, inboxAgentStoppedCount(it))
			}

			if tc.status == "" {
				if _, err := suggestTool(t, h, `{"recap":"The Agent finished; still waiting for the synthetic quote"}`); err != nil {
					t.Fatal(err)
				}
				if state, wake, back := handlingNow(h, it); state != record.HandlingWaiting || wake || back != "" {
					t.Fatalf("recap after the instructed Agent stopped lost the original wait: handling %q, wake %v, back %q; want waiting", state, wake, back)
				}
			} else {
				started := time.Now().Add(-2 * time.Minute)
				h.Service.inbox.Hold()
				it.Agent.StartedAt = &started
				h.Service.inbox.Release()
				h.f.setSessions("server", proto.Session{SessionID: "s1", Status: tc.status})
				h.Service.sweepInboxAgents(ctx, InboxAgentConfig{Enabled: true, TimeoutMinutes: tc.timeoutMinutes}, time.Now())
				if state, _, _ := handlingNow(h, it); state != record.HandlingWaiting {
					t.Fatalf("%s after the waiting-backed Agent stop ended in %q, want waiting", tc.name, state)
				}
			}
			wantCheckIn(t, h, it, 4*time.Hour, tc.name+" waiting restoration after Agent stop")
			followCheckNoFailure(t, h, it)
		})
	}
}

func TestInboxGroupStateWakeAgentStopWhileLookingClearsAgentBack(t *testing.T) {
	ctx := context.Background()
	h := inboxGroupStateTestHub(t, true)
	h.Service.inbox.handing.Lock()
	t.Cleanup(h.Service.inbox.handing.Unlock)
	it := inboxGroupStateTestItem(h, "event-adversarial-stop-looking", true)
	h.Service.inboxAgentStarted(ctx, "session-1", "server", "agent-session", "synthetic Agent task")

	// A newer instruction has already interrupted Agent work, so the stop arrives while handling is looking.
	h.Service.inbox.Hold()
	it.Tell(record.InboxNote{Name: prompts.NoteInstructed}, true, time.Now())
	it.SetHandling(record.HandlingLooking, "", time.Now())
	h.Service.inbox.Release()
	if state, _, back := handlingNow(h, it); state != record.HandlingLooking || back != record.HandlingAgent {
		t.Fatalf("instruction did not interrupt Agent work: handling %q, back %q", state, back)
	}
	h.f.setSessions("server",
		proto.Session{SessionID: "session-1", Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: "agent-session", Status: proto.StatusIdle,
			LastText: "Synthetic Agent result", UpdatedAt: time.Now().UTC()})
	h.Service.inboxAgentTurnSettled(ctx, "server", "agent-session")
	h.Service.deliverPending(ctx)

	if _, _, err := h.Service.suggest(ctx, "session-1", assist.SuggestIn{ProcessingTurn: inboxTestProcessingTurn(h, "session-1"), Recap: "Synthetic recap after the looking stop"}); err != nil {
		t.Fatal(err)
	}
	if state, _, _ := handlingNow(h, it); state != record.HandlingDone {
		t.Fatalf("recap after a stop while looking restored the stopped Agent or another state: %q, want done", state)
	}
}

// A waiting matter was interrupted by an instruction that started an Agent. A source reply during that Agent's work
// must not erase the waiting restoration point: after the Agent stops, a recap-only turn still returns to waiting.
func TestInboxGroupStateWakeReplyDuringWaitingBackedAgentRestoresWaiting(t *testing.T) {
	ctx := context.Background()
	h, _, it := handledHub(t)
	h.Service.inbox.handing.Lock()
	t.Cleanup(h.Service.inbox.handing.Unlock)
	h.Service.inbox.Hold()
	it.Source = inboxGroupStateSource
	it.Group = &InboxGroup{Connector: inboxGroupStateSource, Thread: inboxGroupStateThread}
	h.Service.inbox.Release()

	if _, err := suggestTool(t, h, `{"recap":"Waiting for the synthetic quote","follow":{"who":"Example teammate","next":"Wait for the quote","check_in":"4h"}}`); err != nil {
		t.Fatal(err)
	}
	if code, out := suggestionCall(t, h, it.ID, `{"version":0,"action":"instruct","text":"Investigate the synthetic request"}`); code != 200 {
		t.Fatalf("instruct: %d %v", code, out)
	}
	h.Service.deliverPending(ctx)
	h.Service.inboxAgentStarted(ctx, "s1", "box", "s-sub", "Investigate the synthetic request")
	if state, _, back := handlingNow(h, it); state != record.HandlingAgent || back != record.HandlingWaiting {
		t.Fatalf("Agent startup did not preserve waiting: handling %q, back %q", state, back)
	}

	report := inboxGroupStateReport(it, false, connector.DoneReplied)
	rest, changed := h.Service.inbox.sources.ApplyGroupStates(ctx, inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
	if state, _, _ := handlingNow(h, it); state != record.HandlingAgent {
		t.Fatalf("source reply changed Agent handling to %q", state)
	}
	wantCheckIn(t, h, it, inboxFollowDefault, "source reply during waiting-backed Agent work")
	h.Service.deliverPending(ctx)

	h.f.setSessions("box", proto.Session{MachineID: "box", SessionID: "s-sub", Status: proto.StatusIdle,
		LastText: "Synthetic Agent result", UpdatedAt: time.Now().UTC()})
	h.Service.inboxAgentTurnSettled(ctx, "box", "s-sub")
	h.Service.deliverPending(ctx)
	if state, _, _ := handlingNow(h, it); state != record.HandlingLooking || inboxAgentStoppedCount(it) != 1 {
		t.Fatalf("Agent stop did not return to the processing conversation: handling %q, stops %d", state, inboxAgentStoppedCount(it))
	}

	if _, err := suggestTool(t, h, `{"recap":"The Agent finished; still waiting for the synthetic quote"}`); err != nil {
		t.Fatal(err)
	}
	state, wake, back := handlingNow(h, it)
	if state != record.HandlingWaiting || wake || back != "" {
		t.Fatalf("recap after the source reply and Agent stop lost waiting: handling %q, wake %v, back %q", state, wake, back)
	}
	f := followOf(h, it)
	if f == nil || f.Who != "Example teammate" || f.Next != "Wait for the quote" || f.Checks != 0 || f.Due {
		t.Fatalf("follow after the source reply and Agent stop = %+v", f)
	}
	wantCheckIn(t, h, it, inboxFollowDefault, "waiting restoration after source reply and Agent stop")
	followCheckNoFailure(t, h, it)
}

// The source can echo Persona's direct reply after a due check has already interrupted the wait. SentOf still proves
// that this position is Persona's own send: the echo must not become another owner reply or read wake.
func TestInboxGroupStateWakeOwnSendDuringDueCheck(t *testing.T) {
	for _, tc := range []struct {
		name string
		read bool
		done string
	}{
		{name: "replied", done: connector.DoneReplied},
		{name: "read", read: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := inboxGroupStateTestHub(t, true)
			it := inboxGroupStateTestItem(h, "event-own-send-during-check-"+tc.name, true)
			h.Service.inbox.Hold()
			// This is the persisted state POST /reply leaves: SentOf marks its send and the matter waits.
			it.Agent.SentOf = it.Last
			it.Follow = record.DefaultFollow(time.Now().UTC())
			it.SetHandling(record.HandlingWaiting, "", time.Now().UTC())
			// The scheduled check has begun but its conversation has not answered yet.
			it.Follow.Checks, it.Follow.CheckAt = 1, nil
			it.Tell(record.InboxNote{Name: prompts.NoteCheck, Checks: 1}, true, time.Now().UTC())
			it.SetHandling(record.HandlingLooking, "", time.Now().UTC())
			h.Service.inbox.Release()
			if state, wake, back := handlingNow(h, it); state != record.HandlingLooking || !wake || back != record.HandlingWaiting {
				t.Fatalf("due check did not interrupt the wait: handling=%q wake=%v back=%q", state, wake, back)
			}

			h.Service.inbox.Hold()
			before := rawJSON(it)
			pending := len(it.Agent.Pending)
			h.Service.inbox.Release()
			report := inboxGroupStateReport(it, tc.read, tc.done)
			rest, changed := h.Service.inbox.sources.ApplyGroupStates(ctx, inboxGroupStateTestSource(), []connector.InboxThing{report})
			if len(rest) != 0 {
				t.Fatalf("state report left as an ordinary thing: %+v", rest)
			}

			var want record.InboxItem
			if err := json.Unmarshal(before, &want); err != nil {
				t.Fatal(err)
			}
			if tc.read {
				want.Read = true
				if len(changed) != 1 || changed[0] != h.Service.inboxRef(it) {
					t.Fatalf("own-send read changed = %+v, want only its Read flag", changed)
				}
			} else {
				if len(changed) != 0 {
					t.Errorf("Persona's own source reply was processed as a new reply: %+v", changed)
				}
				if got := len(inboxGroupStateSelfReplies(it)); got != 0 {
					t.Errorf("Persona's own source reply recorded %d self_replied entries, want none", got)
				}
			}
			if got := string(rawJSON(it)); got != string(rawJSON(&want)) {
				t.Errorf("own-send source report changed more than allowed:\nwant %s\n got %s", rawJSON(&want), got)
			}
			if f := followOf(h, it); f == nil || f.Checks != 1 || f.CheckAt != nil {
				t.Errorf("own-send source report disturbed the active check: %+v", f)
			}
			h.Service.inbox.Hold()
			afterPending := len(it.Agent.Pending)
			h.Service.inbox.Release()
			if afterPending != pending {
				t.Fatalf("own-send source report queued another wake: pending %d -> %d", pending, afterPending)
			}
		})
	}
}

// Agent A and then Agent B belong to the same matter. An older Agent's stop is still timeline history, but it must not
// clear a newer instruction's restoration point: a recap-only turn returns to B, which is still running.
func TestInboxGroupStateWakeOlderAgentStopRecapKeepsNewerAgent(t *testing.T) {
	ctx := context.Background()
	h, _, it := handledHub(t)
	h.Service.inbox.handing.Lock()
	t.Cleanup(h.Service.inbox.handing.Unlock)

	h.Service.inboxAgentStarted(ctx, "s1", "box", "agent-a", "first synthetic Agent task")
	h.Service.inboxAgentStarted(ctx, "s1", "box", "agent-b", "second synthetic Agent task")
	if link := it.LatestAgentLink(); link == nil || link.MachineID != "box" || link.SessionID != "agent-b" {
		t.Fatalf("current Agent link = %+v, want Agent B", link)
	}

	if code, out := suggestionCall(t, h, it.ID, `{"version":0,"action":"instruct","text":"Check the newer synthetic instruction"}`); code != 200 {
		t.Fatalf("instruct: %d %v", code, out)
	}
	h.Service.deliverPending(ctx)
	if state, _, back := handlingNow(h, it); state != record.HandlingLooking || back != record.HandlingAgent {
		t.Fatalf("instruction did not interrupt Agent B: handling %q, back %q", state, back)
	}

	h.f.setSessions("box",
		proto.Session{MachineID: "box", SessionID: "agent-a", Status: proto.StatusIdle,
			LastText: "Older synthetic Agent result", UpdatedAt: time.Now().UTC()},
		proto.Session{MachineID: "box", SessionID: "agent-b", Status: proto.StatusWorking,
			LastText: "Newer synthetic Agent still running", UpdatedAt: time.Now().UTC()})
	h.Service.inboxAgentTurnSettled(ctx, "box", "agent-a")
	h.Service.deliverPending(ctx)

	if got := inboxAgentStoppedCount(it); got != 1 {
		t.Fatalf("Agent A stops = %d, want one", got)
	}
	if stop := latestInboxAgentStop(t, it); stop.Link == nil || stop.Link.MachineID != "box" || stop.Link.SessionID != "agent-a" {
		t.Fatalf("recorded stop = %+v, want Agent A", stop)
	}

	if _, _, err := h.Service.suggest(ctx, "s1", assist.SuggestIn{ProcessingTurn: inboxTestProcessingTurn(h, "s1"), Recap: "Synthetic recap while Agent B continues"}); err != nil {
		t.Fatal(err)
	}
	state, wake, back := handlingNow(h, it)
	if state != record.HandlingAgent || wake || back != record.HandlingAgent {
		t.Fatalf("recap after Agent A stopped lost running Agent B: handling %q, wake %v, back %q; want agent with agent restoration", state, wake, back)
	}
	if got := inboxAgentStoppedCount(it); got != 1 {
		t.Fatalf("Agent A stops after recap = %d, want one", got)
	}
}

// A waiting matter's instruction starts Agent A and then Agent B. Agent A's older stop must not replace the waiting
// restoration point while B is still current; after B stops, a recap-only turn belongs back in waiting.
func TestInboxGroupStateWakeOlderStopPreservesWaitingBehindNewerAgent(t *testing.T) {
	ctx := context.Background()
	h, _, it := handledHub(t)
	h.Service.inbox.handing.Lock()
	t.Cleanup(h.Service.inbox.handing.Unlock)

	if _, err := suggestTool(t, h, `{"recap":"Waiting for the synthetic quote","follow":{"who":"Example teammate","next":"Wait for the quote","check_in":"4h"}}`); err != nil {
		t.Fatal(err)
	}
	if code, out := suggestionCall(t, h, it.ID, `{"version":0,"action":"instruct","text":"Investigate with two synthetic Agents"}`); code != 200 {
		t.Fatalf("instruct: %d %v", code, out)
	}
	h.Service.deliverPending(ctx)
	h.Service.inboxAgentStarted(ctx, "s1", "box", "agent-a", "first synthetic Agent task")
	h.Service.inboxAgentStarted(ctx, "s1", "box", "agent-b", "second synthetic Agent task")
	if state, _, back := handlingNow(h, it); state != record.HandlingAgent || back != record.HandlingWaiting {
		t.Fatalf("Agent startup lost waiting: handling %q, back %q", state, back)
	}

	h.f.setSessions("box",
		proto.Session{MachineID: "box", SessionID: "agent-a", Status: proto.StatusIdle,
			LastText: "Older synthetic Agent result", UpdatedAt: time.Now().UTC()},
		proto.Session{MachineID: "box", SessionID: "agent-b", Status: proto.StatusWorking,
			LastText: "Newer synthetic Agent still running", UpdatedAt: time.Now().UTC()})
	h.Service.inboxAgentTurnSettled(ctx, "box", "agent-a")
	h.Service.deliverPending(ctx)
	if state, _, back := handlingNow(h, it); state != record.HandlingAgent || back != record.HandlingWaiting {
		t.Errorf("older Agent stop changed the newer Agent's restoration point: handling %q, back %q; want agent backed by waiting", state, back)
	}

	h.f.setSessions("box",
		proto.Session{MachineID: "box", SessionID: "agent-a", Status: proto.StatusIdle,
			LastText: "Older synthetic Agent result", UpdatedAt: time.Now().UTC()},
		proto.Session{MachineID: "box", SessionID: "agent-b", Status: proto.StatusIdle,
			LastText: "Newer synthetic Agent result", UpdatedAt: time.Now().UTC().Add(time.Second)})
	h.Service.inboxAgentTurnSettled(ctx, "box", "agent-b")
	h.Service.deliverPending(ctx)
	if _, err := suggestTool(t, h, `{"recap":"Both synthetic Agents finished; still waiting for the quote"}`); err != nil {
		t.Fatal(err)
	}
	state, wake, back := handlingNow(h, it)
	if state != record.HandlingWaiting || wake {
		t.Fatalf("recap after older and current Agent stops ended in handling %q, wake %v, back %q; want waiting", state, wake, back)
	}
	wantCheckIn(t, h, it, 4*time.Hour, "waiting restoration after two Agent stops")
	followCheckNoFailure(t, h, it)
}

// Agent A and then Agent B belong to the same matter. A's older stop is still delivered to the processing conversation,
// but its wake must not restart B's bounded timeout when B's node is unreachable.
func TestInboxGroupStateWakeOlderAgentStopDoesNotRefreshNewerAgentTimeout(t *testing.T) {
	ctx := context.Background()
	h, _, it := handledHub(t)
	h.Service.inbox.handing.Lock()
	t.Cleanup(h.Service.inbox.handing.Unlock)

	h.Service.inboxAgentStarted(ctx, "s1", "box", "agent-a", "first synthetic Agent task")
	h.Service.inboxAgentStarted(ctx, "s1", "box", "agent-b", "second synthetic Agent task")
	if link := it.LatestAgentLink(); link == nil || link.MachineID != "box" || link.SessionID != "agent-b" {
		t.Fatalf("current Agent link = %+v, want Agent B", link)
	}

	cfg := InboxAgentConfig{Enabled: true, TimeoutMinutes: 1}
	started := time.Now().UTC().Add(-4*inboxreconcile.AgentTimeout(cfg.TimeoutMinutes) - time.Second)
	h.Service.inbox.Hold()
	it.Agent.StartedAt = &started
	h.Service.inbox.Release()
	if state, _, _ := handlingNow(h, it); state != record.HandlingAgent {
		t.Fatalf("handling before the older stop = %q, want agent", state)
	}

	h.f.setSessions("box",
		proto.Session{MachineID: "box", SessionID: "agent-a", Status: proto.StatusIdle,
			LastText: "Older synthetic Agent result", UpdatedAt: time.Now().UTC()},
		proto.Session{MachineID: "box", SessionID: "agent-b", Status: proto.StatusWorking,
			LastText: "Newer synthetic Agent still running", UpdatedAt: time.Now().UTC()})
	h.Service.inboxAgentTurnSettled(ctx, "box", "agent-a")
	h.Service.deliverPending(ctx)
	if state, wake, _ := handlingNow(h, it); state != record.HandlingAgent || wake {
		t.Fatalf("older Agent stop was not delivered behind Agent B: handling %q, wake %v", state, wake)
	}
	if got := inboxAgentStoppedCount(it); got != 1 {
		t.Fatalf("Agent stops after A's stop = %d, want one", got)
	}
	if stop := latestInboxAgentStop(t, it); stop.Link == nil || stop.Link.MachineID != "box" || stop.Link.SessionID != "agent-a" {
		t.Fatalf("recorded stop = %+v, want Agent A", stop)
	}

	// An unreachable current Agent has only the four-timeout bound; there is no settled-session answer to wait for.
	h.f.mu.Lock()
	delete(h.f.sessions, "box")
	h.f.mu.Unlock()
	h.Service.sweepInboxAgents(ctx, cfg, time.Now().UTC())

	snapshot := inboxAgentStoppedSnapshot(t, h, it)
	if snapshot.Handling == nil || snapshot.Handling.State != HandlingFailed || snapshot.Agent == nil || snapshot.Agent.State != AgentFailed {
		t.Fatalf("older Agent wake kept the expired current Agent alive: handling %+v, agent %+v", snapshot.Handling, snapshot.Agent)
	}
	if got := inboxAgentStoppedCount(&snapshot); got != 1 {
		t.Fatalf("Agent stops after the sweep = %d, want only Agent A's stop", got)
	}
	if stop := latestInboxAgentStop(t, &snapshot); stop.Link == nil || stop.Link.MachineID != "box" || stop.Link.SessionID != "agent-a" {
		t.Fatalf("stop retained after the sweep = %+v, want Agent A", stop)
	}
}

// A source reply wakes the processing conversation but is not activity by the current Agent. Reusing the processing
// wake's StartedAt as the Agent's timeout clock lets an already expired, unreachable Agent wait for four more timeouts.
func TestInboxGroupStateWakeReplyDoesNotRefreshCurrentAgentTimeout(t *testing.T) {
	ctx := context.Background()
	h := inboxGroupStateTestHub(t, true)
	h.Service.inbox.handing.Lock()
	t.Cleanup(h.Service.inbox.handing.Unlock)
	it := inboxGroupStateTestItem(h, "event-r7-agent-timeout", true)
	h.Service.inboxAgentStarted(ctx, "session-1", "box", "agent-session", "synthetic Agent task")

	cfg := InboxAgentConfig{Enabled: true, TimeoutMinutes: 1}
	started := time.Now().UTC().Add(-4*inboxreconcile.AgentTimeout(cfg.TimeoutMinutes) - time.Second)
	h.Service.inbox.Hold()
	it.Agent.StartedAt = &started
	h.Service.inbox.Release()

	report := inboxGroupStateReport(it, false, connector.DoneReplied)
	rest, changed := h.Service.inbox.sources.ApplyGroupStates(ctx, inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
	h.Service.deliverPending(ctx)

	// The current Agent's node is unreachable, so only the existing four-timeout bound can settle it.
	h.f.mu.Lock()
	delete(h.f.sessions, "box")
	h.f.mu.Unlock()
	h.Service.sweepInboxAgents(ctx, cfg, time.Now().UTC())

	snapshot := inboxAgentStoppedSnapshot(t, h, it)
	if snapshot.Handling == nil || snapshot.Handling.State != HandlingFailed || snapshot.Agent == nil || snapshot.Agent.State != AgentFailed {
		t.Fatalf("source reply refreshed the expired Agent's timeout: handling %+v, agent %+v", snapshot.Handling, snapshot.Agent)
	}
}

// Agent A's older stop is still delivered to the processing conversation while current Agent B continues. Delivery is
// informational only: it must not wake the conversation or replace B's handling state, restoration point or turn clock.
func TestInboxGroupStateWakeOlderAgentStopDeliveryPreservesCurrentAgent(t *testing.T) {
	ctx := context.Background()
	h, _, it := handledHub(t)
	h.Service.inbox.handing.Lock()
	t.Cleanup(h.Service.inbox.handing.Unlock)

	h.Service.inboxAgentStarted(ctx, "s1", "box", "agent-a", "first synthetic Agent task")
	h.Service.inboxAgentStarted(ctx, "s1", "box", "agent-b", "second synthetic Agent task")
	started := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	h.Service.inbox.Hold()
	it.Agent.StartedAt = &started
	h.Service.inbox.Release()
	before := inboxAgentStoppedSnapshot(t, h, it)
	if before.Handling == nil || before.Agent == nil || before.Handling.State != record.HandlingAgent || before.Agent.StartedAt == nil {
		t.Fatalf("Agent B setup: handling %+v, agent %+v", before.Handling, before.Agent)
	}

	const olderResult = "Older synthetic Agent result"
	h.f.setSessions("box",
		proto.Session{MachineID: "box", SessionID: "agent-a", Status: proto.StatusIdle,
			LastText: olderResult, UpdatedAt: time.Now().UTC()},
		proto.Session{MachineID: "box", SessionID: "agent-b", Status: proto.StatusWorking,
			LastText: "Newer synthetic Agent still running", UpdatedAt: time.Now().UTC()})
	h.Service.inboxAgentTurnSettled(ctx, "box", "agent-a")

	// Do not call deliverPending: the stop itself must schedule delivery of its non-waking note.
	told := toldConv(t, h, "Agent 停了")
	for _, want := range []string{olderResult, "agent-a"} {
		if !strings.Contains(told, want) {
			t.Errorf("Agent A's stop notice lacks %q:\n%s", want, told)
		}
	}

	after := inboxAgentStoppedSnapshot(t, h, it)
	if got := inboxAgentStoppedCount(&after); got != 1 {
		t.Fatalf("Agent stops = %d, want only Agent A's stop", got)
	}
	if stop := latestInboxAgentStop(t, &after); stop.Link == nil || stop.Link.MachineID != "box" ||
		stop.Link.SessionID != "agent-a" || stop.Detail != olderResult {
		t.Fatalf("recorded stop = %+v, want Agent A", stop)
	}
	if after.Handling.State != before.Handling.State || after.Agent.Back != before.Agent.Back ||
		after.Agent.StartedAt == nil || !after.Agent.StartedAt.Equal(*before.Agent.StartedAt) {
		t.Fatalf("Agent A's delivery changed current Agent B: before handling %q, back %q, started %v; after handling %q, back %q, started %v",
			before.Handling.State, before.Agent.Back, before.Agent.StartedAt,
			after.Handling.State, after.Agent.Back, after.Agent.StartedAt)
	}
	if link := after.LatestAgentLink(); link == nil || link.MachineID != "box" || link.SessionID != "agent-b" {
		t.Fatalf("current Agent link = %+v, want Agent B", link)
	}
}

// The self_replied note asks a matter that waits on the other side for recap + follow. A follow handed in while the
// current Agent still runs is the wait behind that Agent: it must not replace HandlingAgent, the Agent's stop still hands
// the matter back to its processing conversation, and that turn ending with a recap only, no draft or a timeout restores
// the same four-hour wait (none of them is a handling failure).
func TestInboxGroupStateWakeFollowSurvivesCurrentAgentStop(t *testing.T) {
	for _, tc := range []struct {
		name           string
		timeoutMinutes int    // sweep rows: the stop's turn ends without a draft, or times out
		status         string // the processing conversation's session at the sweep; empty: the turn hands in a recap
	}{
		{name: "recap"},
		{name: "no_draft", timeoutMinutes: 15, status: proto.StatusIdle},
		{name: "timeout", timeoutMinutes: 1, status: proto.StatusWorking},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := inboxGroupStateTestHub(t, true)
			h.Service.inbox.handing.Lock()
			t.Cleanup(h.Service.inbox.handing.Unlock)
			it := inboxGroupStateTestItem(h, "event-follow-agent-stop-"+tc.name, true)
			h.Service.inboxAgentStarted(ctx, "session-1", "box", "agent-session", "synthetic Agent task")

			report := inboxGroupStateReport(it, false, connector.DoneReplied)
			rest, changed := h.Service.inbox.sources.ApplyGroupStates(ctx, inboxGroupStateTestSource(), []connector.InboxThing{report})
			requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))
			h.Service.deliverPending(ctx)
			_, _, err := h.Service.suggest(ctx, "session-1", assist.SuggestIn{ProcessingTurn: inboxTestProcessingTurn(h, "session-1"),
				Recap:  "The owner replied; keep waiting while the synthetic Agent finishes",
				Follow: &suggestFollow{Who: "Example teammate", Next: "Wait for the answer", CheckIn: "4h"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if state, _, _ := handlingNow(h, it); state != record.HandlingAgent {
				t.Fatalf("the prompted recap + follow replaced the running Agent with %q", state)
			}

			h.f.setSessions("box", proto.Session{MachineID: "box", SessionID: "agent-session", Status: proto.StatusIdle,
				LastText: "Synthetic Agent result", UpdatedAt: time.Now().UTC()})
			h.Service.inboxAgentTurnSettled(ctx, "box", "agent-session")
			h.Service.deliverPending(ctx)
			if got := inboxAgentStoppedCount(it); got != 1 {
				t.Fatalf("Agent stops = %d, want one", got)
			}
			if state, _, back := handlingNow(h, it); state != record.HandlingLooking || back != record.HandlingWaiting {
				t.Fatalf("the current Agent's stop left handling %q with back %q, want looking behind waiting", state, back)
			}

			if tc.status == "" {
				if _, _, err := h.Service.suggest(ctx, "session-1", assist.SuggestIn{ProcessingTurn: inboxTestProcessingTurn(h, "session-1"), Recap: "The Agent finished; the wait is unchanged"}); err != nil {
					t.Fatal(err)
				}
			} else {
				started := time.Now().Add(-2 * time.Minute)
				h.Service.inbox.Hold()
				it.Agent.StartedAt = &started
				h.Service.inbox.Release()
				h.f.setSessions("server", proto.Session{SessionID: "session-1", Status: tc.status})
				h.Service.sweepInboxAgents(ctx, InboxAgentConfig{Enabled: true, TimeoutMinutes: tc.timeoutMinutes}, time.Now())
			}
			if state, wake, back := handlingNow(h, it); state != record.HandlingWaiting || wake {
				t.Fatalf("%s after the current Agent's stop discarded the follow: handling %q, wake %v, back %q; want waiting",
					tc.name, state, wake, back)
			}
			wantCheckIn(t, h, it, 4*time.Hour, tc.name+" follow restored after the current Agent stop")
			followCheckNoFailure(t, h, it)
		})
	}
}
