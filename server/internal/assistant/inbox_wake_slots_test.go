//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func wakeSlotsDeferredNotes(it *record.InboxItem) []record.InboxNote {
	var out []record.InboxNote
	if it.Agent != nil {
		for _, n := range it.Agent.Pending {
			if n.Deferred {
				out = append(out, n)
			}
		}
	}
	return out
}

// A current Agent whose settled stop is waiting for capacity is not still running. The sweep must leave both its
// handling state and its complete notification alone until the ordinary admission path delivers them.
func TestInboxWakeSlotsDeferredSettledStopSurvivesSweep(t *testing.T) {
	ctx := context.Background()
	h, it, sess := newInboxAgentStoppedHub(t)
	cfg := InboxAgentConfig{Enabled: true, Concurrency: 1, TimeoutMinutes: 1}
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent = cfg })
	busy := wakeSlotsOccupyOnlySlot(h, "wake-slots-round1-sweep-busy")
	if !h.Service.recordInboxAgentStops(ctx, sess) {
		t.Fatal("the Agent stop was not recorded")
	}
	started := time.Now().Add(-5 * time.Minute)
	h.Service.inbox.Hold()
	it.Agent.StartedAt = &started
	h.Service.inbox.Release()

	h.Service.sweepInboxAgents(ctx, cfg, time.Now())

	h.Service.inbox.Hold()
	state := it.Handling.State
	deferredAt := it.Agent.DeferredAt
	deferred := wakeSlotsDeferredNotes(it)
	kinds := chainKinds(it)
	h.Service.inbox.Release()
	if state != record.HandlingAgent || deferredAt == nil || len(deferred) != 1 || deferred[0].Name != prompts.NoteAgentStopped {
		t.Fatalf("the sweep settled or damaged a held stop: handling %q, deferred_at %v, notes %+v", state, deferredAt, deferred)
	}
	for _, kind := range kinds {
		if kind == ChainFailed {
			t.Fatalf("a known-settled deferred stop timed out: %v", kinds)
		}
	}

	wakeSlotsAgentTestRelease(t, h, busy)
	h.Service.checkInboxFollowUps(ctx, cfg, time.Now())
	h.Service.deliverPending(ctx)
	toldConv(t, h, sess.LastText)
	if got := wakeSlotsAgentTestDeliveries(h, sess.LastText); got != 1 {
		t.Fatalf("the held stop was delivered %d times after capacity freed, want once", got)
	}
}

// Selective delivery can discover a missing processing conversation while sending only an informational note. The
// deferred wake still needs a replacement conversation, but its first message waits for the same capacity admission.
func TestInboxWakeSlotsMissingChatRecoveryCarriesDeferredWake(t *testing.T) {
	ctx := context.Background()
	h, it, sess := newInboxAgentStoppedHub(t)
	cfg := InboxAgentConfig{Enabled: true, Concurrency: 1}
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent = cfg })
	busy := wakeSlotsOccupyOnlySlot(h, "wake-slots-round1-recovery-busy")
	if !h.Service.recordInboxAgentStops(ctx, sess) {
		t.Fatal("the Agent stop was not recorded")
	}
	const informational = "Synthetic informational reply"
	h.Service.inbox.Hold()
	it.Recap = "Synthetic recovery recap"
	it.Tell(record.InboxNote{Name: prompts.NoteSent, Text: informational}, false, time.Now())
	h.Service.inbox.Release()
	h.f.setSessions("server")
	h.f.mu.Lock()
	h.f.failSend = fmt.Errorf("no such session")
	h.f.mu.Unlock()

	h.Service.deliverNotes(ctx, h.Service.inbox.inboxRef(it))

	h.Service.inbox.Hold()
	a := it.Agent
	deferred := wakeSlotsDeferredNotes(it)
	if a.SessionID != "" || a.State != record.AgentQueued || !a.Wake || a.DeferredAt == nil || !a.FoundGone("s1") ||
		len(deferred) != 1 || deferred[0].Name != prompts.NoteAgentStopped {
		h.Service.inbox.Release()
		t.Fatalf("gone-chat recovery lost the held wake: agent %+v, deferred notes %+v", a, deferred)
	}
	h.Service.inbox.Release()

	starts := h.f.made
	h.f.mu.Lock()
	h.f.failSend = nil
	h.f.mu.Unlock()
	h.Service.startInboxAgents(ctx, cfg)
	if got := h.f.made; got != starts {
		t.Fatalf("recovery bypassed the occupied slot: starts %d -> %d", starts, got)
	}

	wakeSlotsAgentTestRelease(t, h, busy)
	h.Service.startInboxAgents(ctx, cfg)
	if got := h.f.made; got != starts+1 {
		t.Fatalf("recovery starts after capacity freed = %d, want %d", got, starts+1)
	}
	h.Service.inbox.Hold()
	a = it.Agent
	left := append([]record.InboxNote(nil), a.Pending...)
	deferredAt := it.Agent.DeferredAt
	session := a.SessionID
	h.Service.inbox.Release()
	if session == "" || deferredAt != nil || len(left) != 0 {
		t.Fatalf("the replacement conversation did not carry the held work: session %q, deferred_at %v, pending %+v", session, deferredAt, left)
	}
	first := h.f.lastSend(t)["text"].(string)
	for _, want := range []string{"Synthetic recovery recap", informational, sess.LastText} {
		if !strings.Contains(first, want) {
			t.Errorf("the replacement conversation's first message lacks %q:\n%s", want, first)
		}
	}
}

// Confirming a reply, confirming an Agent and replying directly all queue informational notes without asking for a
// turn. None of them may turn an older deferred source wake into ready delivery or discard its queue position.
func TestInboxWakeSlotsNonWakingRepliesPreserveDeferredWork(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, *inboxHub, *record.InboxItem)
		act     func(*testing.T, *inboxHub, *record.InboxItem) (int, map[string]any)
	}{
		{
			name: "confirm reply",
			prepare: func(t *testing.T, h *inboxHub, it *record.InboxItem) {
				if _, err := suggestTool(t, h, `{"kind":"reply","text":"Synthetic confirmed reply"}`); err != nil {
					t.Fatal(err)
				}
			},
			act: func(t *testing.T, h *inboxHub, it *record.InboxItem) (int, map[string]any) {
				return suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`)
			},
		},
		{
			name: "confirm Agent",
			prepare: func(t *testing.T, h *inboxHub, it *record.InboxItem) {
				if _, err := suggestTool(t, h, `{"kind":"agent","text":"Synthetic confirmed Agent instruction"}`); err != nil {
					t.Fatal(err)
				}
			},
			act: func(t *testing.T, h *inboxHub, it *record.InboxItem) (int, map[string]any) {
				return suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`)
			},
		},
		{
			name: "direct reply",
			prepare: func(t *testing.T, h *inboxHub, it *record.InboxItem) {
				h.Service.inbox.Hold()
				it.SetHandling(record.HandlingWaiting, "", time.Now())
				h.Service.inbox.Release()
			},
			act: func(t *testing.T, h *inboxHub, it *record.InboxItem) (int, map[string]any) {
				return inboxCall(t, h.routes(), "POST", "/api/v1/inbox/"+it.ID+"/reply", `{"text":"Synthetic direct reply"}`)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h, _, it := handledHub(t)
			h.Service.inbox.handing.Lock()
			t.Cleanup(h.Service.inbox.handing.Unlock)
			tc.prepare(t, h, it)
			wakeSlotsBypassTestFillCapacity(t, h)
			held := record.InboxNote{Name: prompts.NoteSelfRead}
			h.Service.inbox.Hold()
			it.QueueWake(held, false, time.Now())
			h.Service.inbox.Release()

			code, out := tc.act(t, h, it)
			if code != 200 {
				t.Fatalf("non-waking action: %d %v", code, out)
			}
			h.Service.deliverPending(ctx)

			h.Service.inbox.Hold()
			deferredAt := it.Agent.DeferredAt
			wake := it.Agent.Wake
			deferred := wakeSlotsDeferredNotes(it)
			pending := append([]record.InboxNote(nil), it.Agent.Pending...)
			h.Service.inbox.Release()
			if deferredAt == nil || wake || len(deferred) != 1 || deferred[0].Name != prompts.NoteSelfRead || len(pending) != 1 {
				t.Fatalf("the informational action consumed held work: deferred_at %v, wake %v, pending %+v", deferredAt, wake, pending)
			}
			readyOnly := renderNote(held, h.Service.owner(ctx))
			if sent := strings.Join(h.f.sentToAgents(), "\n"); strings.Contains(sent, readyOnly) {
				t.Fatalf("the deferred source note was delivered without admission:\n%s", sent)
			}
		})
	}
}

// A source wake admitted in a pass owns that pass's slot even when the matter already made three empty checks. The
// terminal no-capacity path must not subsequently mark the same admitted turn done and release its reservation.
func TestInboxWakeSlotsSourceAdmissionSkipsTerminalDueCheck(t *testing.T) {
	ctx := context.Background()
	h, it, now := followCheckHub(t, inboxFollowUpAskChecks)
	cfg := InboxAgentConfig{Enabled: true, Concurrency: 1}
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent = cfg })
	queued := actionItem("wake-slots-round1-terminal-queued", now)
	queued.Agent = &record.InboxAgent{State: record.AgentQueued, Task: "Inspect the synthetic queued matter", Of: queued.Last}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[queued.ID] = queued
	it.QueueWake(record.InboxNote{Name: prompts.NoteSelfRead}, false, now)
	beforeKinds := append([]string(nil), chainKinds(it)...)
	h.Service.inbox.Release()

	h.Service.checkInboxFollowUps(ctx, cfg, now)
	h.Service.startInboxAgents(ctx, cfg)

	state, wake, _ := handlingNow(h, it)
	h.Service.inbox.Hold()
	running := it.ConversationRunning()
	f := it.Follow
	kinds := append([]string(nil), chainKinds(it)...)
	h.Service.inbox.Release()
	if state != record.HandlingLooking || !wake || !running || h.f.made != 0 {
		t.Fatalf("the admitted source wake lost its slot: handling %q, wake %v, running %v, starts %d", state, wake, running, h.f.made)
	}
	if f == nil || f.Checks != inboxFollowUpAskChecks || f.CheckAt == nil || f.Due {
		t.Fatalf("source admission ran the terminal check transition: %+v", f)
	}
	if len(kinds) != len(beforeKinds) {
		t.Fatalf("source admission added a terminal check step: before %v, after %v", beforeKinds, kinds)
	}
}

func wakeSlotsOccupyOnlySlot(h *inboxHub, id string) *record.InboxItem {
	now := time.Now().UTC()
	busy := actionItem(id, now)
	busy.Agent = &record.InboxAgent{State: record.AgentRunning, MachineID: "server", SessionID: id + "-session", Of: busy.Last}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[busy.ID] = busy
	busy.SetHandling(record.HandlingLooking, "", now)
	h.Service.inbox.Release()
	return busy
}

// A user's instruction is deliberately uncapped, but overtaking a held stop must not make the already-stopped Agent
// the restoration point of the combined turn. The immediate pre-cap path cleared that restoration point first.
func TestInboxWakeSlotsInstructAfterDeferredStopDoesNotRestoreAgent(t *testing.T) {
	ctx := context.Background()
	h, it, sess := newInboxAgentStoppedHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled, c.Agent.Concurrency = true, 1 })
	wakeSlotsOccupyOnlySlot(h, "wake-slots-adversarial-instruct-busy")
	if !h.Service.recordInboxAgentStops(ctx, sess) {
		t.Fatal("the Agent stop was not recorded")
	}
	h.Service.inbox.Hold()
	deferred := it.Agent.DeferredAt != nil
	h.Service.inbox.Release()
	if !deferred {
		t.Fatal("the test stop did not wait for the occupied slot")
	}

	code, out := suggestionCall(t, h, it.ID, `{"version":0,"action":"instruct","text":"Investigate after the stop"}`)
	if code != 200 {
		t.Fatalf("uncapped instruction at full capacity: %d %v", code, out)
	}
	toldConv(t, h, "Investigate after the stop") // the user's note and the held stop are both delivered immediately
	if _, _, err := h.Service.suggest(ctx, "s1", assist.SuggestIn{ProcessingTurn: inboxTestProcessingTurn(h, "s1"), Recap: "Recap after the instruction and Agent result"}); err != nil {
		t.Fatal(err)
	}
	state, _, back := handlingNow(h, it)
	if state != record.HandlingDone || back == record.HandlingAgent {
		t.Fatalf("the combined turn restored the stopped Agent: handling %q, back %q; want done", state, back)
	}
}

// When a stop and then a source reply wait for the same slot, admitting both must preserve the reply's waiting
// restoration point. Otherwise an idle processing turn is treated as a failure instead of returning to its follow.
func TestInboxWakeSlotsStopThenReplyAdmissionRestoresWaiting(t *testing.T) {
	ctx := context.Background()
	h := inboxGroupStateTestHub(t, true)
	h.Service.inbox.handing.Lock()
	t.Cleanup(h.Service.inbox.handing.Unlock)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled, c.Agent.Concurrency = true, 1 })
	it := inboxGroupStateTestItem(h, "wake-slots-adversarial-stop-reply", true)
	h.Service.inboxAgentStarted(ctx, "session-1", "box", "agent-session", "synthetic Agent task")
	busy := wakeSlotsOccupyOnlySlot(h, "wake-slots-adversarial-stop-reply-busy")
	sess := proto.Session{MachineID: "box", SessionID: "agent-session", Status: proto.StatusIdle,
		LastText: "Synthetic Agent result", UpdatedAt: time.Now().UTC()}
	if !h.Service.recordInboxAgentStops(ctx, sess) {
		t.Fatal("the Agent stop was not recorded")
	}
	report := inboxGroupStateReport(it, false, connector.DoneReplied)
	rest, changed := h.Service.inbox.sources.ApplyGroupStates(ctx, inboxGroupStateTestSource(), []connector.InboxThing{report})
	requireInboxGroupStateChange(t, rest, changed, h.Service.inbox.inboxRef(it))

	h.Service.inbox.Hold()
	busy.SetHandling(record.HandlingWaiting, "", time.Now().UTC())
	h.Service.inbox.Release()
	h.Service.checkInboxFollowUps(ctx, InboxAgentConfig{Enabled: true, Concurrency: 1}, time.Now())
	h.Service.deliverPending(ctx)
	if state, _, _ := handlingNow(h, it); state != record.HandlingLooking {
		t.Fatalf("the held notifications were not admitted after capacity freed: handling %q", state)
	}

	started := time.Now().Add(-2 * time.Minute)
	h.Service.inbox.Hold()
	it.Agent.StartedAt = &started
	h.Service.inbox.Release()
	h.f.setSessions("server", proto.Session{SessionID: "session-1", Status: proto.StatusIdle})
	h.Service.sweepInboxAgents(ctx, InboxAgentConfig{Enabled: true, Concurrency: 1}, time.Now())
	state, _, back := handlingNow(h, it)
	if state != record.HandlingWaiting {
		t.Fatalf("an empty combined stop/reply turn lost its follow: handling %q, back %q; want waiting", state, back)
	}
	followCheckNoFailure(t, h, it)
}

func wakeSlotsLatestAgentLink(t *testing.T, h *inboxHub, it *record.InboxItem) record.InboxChainLink {
	t.Helper()
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	link := it.LatestAgentLink()
	if link == nil {
		t.Fatal("the item has no current Agent link")
	}
	return *link
}

// A stop deferred while its Agent was current becomes informational after the user confirms a newer Agent. Admitting
// that old result must neither wake the processing conversation nor hide the newer Agent from ordinary sweep timeouts.
func TestInboxWakeSlotsStaleDeferredStopDoesNotWakeConfirmedAgent(t *testing.T) {
	ctx := context.Background()
	h, it, sessA := newInboxAgentStoppedHub(t)
	cfg := InboxAgentConfig{Enabled: true, Concurrency: 1, TimeoutMinutes: 1}
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent = cfg })
	busy := wakeSlotsOccupyOnlySlot(h, "wake-slots-stale-stop-busy")
	if !h.Service.recordInboxAgentStops(ctx, sessA) {
		t.Fatal("Agent A's stop was not recorded")
	}
	if _, err := suggestTool(t, h, `{"kind":"agent","text":"Synthetic Agent B instruction","machine":"box"}`); err != nil {
		t.Fatal(err)
	}
	h.f.mu.Lock()
	h.f.agents = 41 // keep Agent B's session distinct from the processing conversation and Agent A
	h.f.mu.Unlock()
	code, out := suggestionCall(t, h, it.ID, `{"version":1,"action":"confirm"}`)
	if code != 200 {
		t.Fatalf("confirm Agent B: %d %v", code, out)
	}
	h.Service.deliverNotes(ctx, h.Service.inbox.inboxRef(it)) // finish the confirmation's informational send before counting Agent A's result
	linkB := wakeSlotsLatestAgentLink(t, h, it)
	if linkB.MachineID != "box" || linkB.SessionID == sessA.SessionID {
		t.Fatalf("Agent B did not become the latest Agent: %+v", linkB)
	}
	if state, _, _ := handlingNow(h, it); state != record.HandlingAgent {
		t.Fatalf("confirming Agent B did not retain HandlingAgent: %q", state)
	}
	if got := wakeSlotsAgentTestDeliveries(h, sessA.LastText); got != 0 {
		t.Fatalf("Agent A's deferred result was delivered %d times before admission", got)
	}
	sessB := proto.Session{MachineID: linkB.MachineID, SessionID: linkB.SessionID, Status: proto.StatusWorking, UpdatedAt: time.Now().UTC()}
	h.f.setSessions("box", sessA, sessB)

	wakeSlotsAgentTestRelease(t, h, busy)
	h.Service.checkInboxFollowUps(ctx, cfg, time.Now())

	h.Service.inbox.Hold()
	state := it.Handling.State
	wake := it.Agent.Wake
	wakeSlot := it.Agent.WakeSlot
	h.Service.inbox.Release()
	_, _, running := h.Service.inbox.AutoStartsPlanned()
	if state != record.HandlingAgent || wake || wakeSlot || running != 0 {
		t.Fatalf("stale Agent A consumed B's handling or a capacity slot: handling %q, wake %v, wake_slot %v, running %d", state, wake, wakeSlot, running)
	}

	h.Service.deliverPending(ctx)
	toldConv(t, h, sessA.LastText)
	if got := wakeSlotsAgentTestDeliveries(h, sessA.LastText); got != 1 {
		t.Fatalf("Agent A's informational result was delivered %d times, want once", got)
	}
	stored := wakeSlotsAgentTestStoredItem(t, h, it.ID)
	if got := len(wakeSlotsAgentTestStopEntries(&stored)); got != 1 {
		t.Fatalf("Agent A has %d durable stop entries, want exactly one", got)
	}
	if _, _, err := h.Service.suggest(ctx, "s1", assist.SuggestIn{Recap: "Synthetic recap while Agent B runs", ProcessingTurn: inboxTestProcessingTurn(h, "s1")}); err != nil {
		t.Fatal(err)
	}
	if state, _, _ := handlingNow(h, it); state != record.HandlingAgent {
		t.Fatalf("a recap-only outcome falsely completed running Agent B: %q", state)
	}

	started := time.Now().Add(-5 * time.Minute)
	h.Service.inbox.Hold()
	it.Agent.StartedAt = &started
	h.Service.inbox.Release()
	h.Service.sweepInboxAgents(ctx, cfg, time.Now())
	if state, _, _ := handlingNow(h, it); state != record.HandlingAgent {
		t.Fatalf("working Agent B did not retain ordinary sweep supervision: %q", state)
	}

	// A reachable node that no longer has B retains the existing four-timeout failure behavior.
	h.f.setSessions("box", sessA)
	h.Service.sweepInboxAgents(ctx, cfg, time.Now())
	if state, _, _ := handlingNow(h, it); state != HandlingFailed {
		t.Fatalf("stale Agent A suppressed current Agent B's timeout: %q", state)
	}
}

func wakeSlotsDeferredStopNotes(it *record.InboxItem) []record.InboxNote {
	var out []record.InboxNote
	if it.Agent != nil {
		for _, note := range it.Agent.Pending {
			if note.Deferred && note.Name == prompts.NoteAgentStopped {
				out = append(out, note)
			}
		}
	}
	return out
}

// The sweep can be the first observer of a settled current Agent. If capacity defers that newly recorded stop, the
// same sweep must not mistake the item's old Agent start time for a still-running turn and discard the held result.
func TestInboxWakeSlotsSameSweepDeferredSettledStopSurvives(t *testing.T) {
	ctx := context.Background()
	h, it, sess := newInboxAgentStoppedHub(t)
	cfg := InboxAgentConfig{Enabled: true, Concurrency: 1, TimeoutMinutes: 1}
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent = cfg })
	busy := wakeSlotsOccupyOnlySlot(h, "wake-slots-same-sweep-busy")
	started := time.Now().Add(-5 * time.Minute)
	h.Service.inbox.Hold()
	it.Agent.StartedAt = &started
	it.Agent.Back = ""
	h.Service.inbox.Release()

	// Do not record the stop first: this sweep must discover it through the reachable node.
	h.Service.sweepInboxAgents(ctx, cfg, time.Now())

	stored := wakeSlotsAgentTestStoredItem(t, h, it.ID)
	if stored.Agent == nil || stored.Handling == nil {
		t.Fatalf("the same sweep lost the item's handling state: %+v", stored)
	}
	stops := wakeSlotsAgentTestStopEntries(&stored)
	stopNotes := wakeSlotsAgentTestStopNotes(&stored)
	deferred := wakeSlotsDeferredStopNotes(&stored)
	for _, entry := range stored.Chain {
		if entry.Kind == ChainFailed {
			t.Fatalf("a settled stop discovered by the same sweep timed out: %+v", stored.Chain)
		}
	}
	if stored.Handling.State != record.HandlingAgent || stored.Agent.DeferredAt == nil {
		t.Fatalf("the same sweep did not preserve the deferred stop: handling %+v, agent %+v", stored.Handling, stored.Agent)
	}
	if len(stops) != 1 || len(stopNotes) != 1 || len(deferred) != 1 {
		t.Fatalf("durable stops %d, stop notes %d, deferred stop notes %d; want one of each: %+v", len(stops), len(stopNotes), len(deferred), stored.Agent)
	}
	if deferred[0].Text != sess.LastText || deferred[0].Machine != sess.MachineID || deferred[0].Session != sess.SessionID {
		t.Fatalf("the durable deferred notification lost the Agent result: %+v", deferred[0])
	}
	if got := wakeSlotsAgentTestDeliveries(h, sess.LastText); got != 0 {
		t.Fatalf("the held stop was delivered %d times at full capacity", got)
	}

	wakeSlotsAgentTestRelease(t, h, busy)
	h.Service.checkInboxFollowUps(ctx, cfg, time.Now())
	h.Service.deliverPending(ctx)
	toldConv(t, h, sess.LastText)
	if got := wakeSlotsAgentTestDeliveries(h, sess.LastText); got != 1 {
		t.Fatalf("the same-sweep stop was delivered %d times after capacity freed, want once", got)
	}
}
