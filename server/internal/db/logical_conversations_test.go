package db

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func prepareLogicalSwitch(t *testing.T, d *DB) ConversationSwitch {
	t.Helper()
	ctx := t.Context()
	if err := d.AdoptConversation(ctx, "root-machine", "root-chat", "first", "claude", "source-one"); err != nil {
		t.Fatal(err)
	}
	op := ConversationSwitch{OperationID: "switch-one", ExpectedEpoch: 1, SourceSegment: "first", Request: json.RawMessage(`{"launcher":"fake-target"}`)}
	if err := d.BeginConversationSwitch(ctx, "root-machine", "root-chat", op); err != nil {
		t.Fatal(err)
	}
	if err := d.BeginConversationSwitch(ctx, "root-machine", "root-chat", op); err != nil {
		t.Fatalf("operation replay: %v", err)
	}
	other := op
	other.OperationID = "another"
	if err := d.BeginConversationSwitch(ctx, "root-machine", "root-chat", other); !errors.Is(err, ErrConversationSwitchBusy) {
		t.Fatalf("two unfinished switches: %v", err)
	}
	if err := d.PutConversationHandoff(ctx, "root-machine", "root-chat", op.OperationID, json.RawMessage(`{"summary":"fake compaction result"}`)); err != nil {
		t.Fatal(err)
	}
	if err := d.PrepareConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, switchTestTarget("second", "target-chat", "source-two"), SegmentRoute{}, 100); err != nil {
		t.Fatal(err)
	}
	return op
}

func switchTestTarget(segment, session, history string) logwire.Segment {
	return logwire.Segment{ID: segment, MachineID: "target-machine", SessionID: session, Engine: "codex", SourceHistory: history}
}

func TestLastAutoFreshSegmentRequiresAcceptedVisibleOperation(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	const machine, session = "root-machine", "root-chat"
	legacy := prepareLogicalSwitch(t, d)
	check := func(floor, active int, old []string, want int) {
		t.Helper()
		if got, err := d.LastAutoFreshSegment(ctx, machine, session, floor, active, old); err != nil || got != want {
			t.Fatalf("last automatic section = %d, %v, want %d", got, err, want)
		}
	}
	if err := d.ActivateConversationSegment(ctx, machine, session, legacy.OperationID, 1); err != nil {
		t.Fatal(err)
	}
	check(0, 2, []string{legacy.OperationID}, 0)
	if ok, err := d.AcceptIdleConversationSwitch(ctx, machine, session, legacy.OperationID, 1); err != nil || !ok {
		t.Fatalf("accept old operation = %v, %v", ok, err)
	}
	check(0, 2, nil, 0)
	check(0, 2, []string{legacy.OperationID}, 2)
	check(2, 2, []string{legacy.OperationID}, 0)

	op := ConversationSwitch{OperationID: "automatic", ExpectedEpoch: 2, SourceSegment: "second", Request: json.RawMessage(`{"auto_fresh_segment":true}`)}
	if err := d.BeginConversationSwitch(ctx, machine, session, op); err != nil {
		t.Fatal(err)
	}
	if err := d.PrepareConversationSegment(ctx, machine, session, op.OperationID, switchTestTarget("third", "third-chat", "source-three"), SegmentRoute{}, 120); err != nil {
		t.Fatal(err)
	}
	if err := d.ActivateConversationSegment(ctx, machine, session, op.OperationID, 2); err != nil {
		t.Fatal(err)
	}
	check(0, 3, nil, 0)
	if rows, err := d.FreshSessionBoundaries(ctx, machine, session, 0, 3); err != nil || len(rows) != 0 {
		t.Fatalf("unconfirmed auto or unrelated switch exposed: %+v %v", rows, err)
	}
	if ok, err := d.AcceptIdleConversationSwitch(ctx, machine, session, op.OperationID, 2); err != nil || !ok {
		t.Fatalf("accept marked operation = %v, %v", ok, err)
	}
	check(0, 3, []string{legacy.OperationID}, 3)
	check(0, 3, nil, 3)
	check(3, 3, nil, 0)
	if rows, err := d.FreshSessionBoundaries(ctx, machine, session, 0, 3); err != nil || len(rows) != 1 ||
		rows[0].Kind != "auto" || rows[0].Ordinal != 3 || rows[0].AfterSeq != 220 {
		t.Fatalf("unexpected automatic boundary: %+v %v", rows, err)
	}
	if rows, err := d.FreshSessionBoundaries(ctx, machine, session, 3, 3); err != nil || len(rows) != 0 {
		t.Fatalf("old section survived clear: %+v %v", rows, err)
	}
}

func TestLogicalConversationActivationCASAcrossDatabaseConnections(t *testing.T) {
	d, url := historyDB(t)
	op := prepareLogicalSwitch(t, d)
	other, err := Open(t.Context(), url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, database := range []*DB{d, other} {
		wg.Add(1)
		go func(database *DB) {
			defer wg.Done()
			<-start
			results <- database.ActivateConversationSegment(t.Context(), "root-machine", "root-chat", op.OperationID, 1)
		}(database)
	}
	close(start)
	wg.Wait()
	close(results)
	passed, stale := 0, 0
	for err := range results {
		if err == nil {
			passed++
		} else if errors.Is(err, ErrConversationEpoch) || errors.Is(err, ErrConversationSwitchBusy) {
			stale++
		} else {
			t.Fatal(err)
		}
	}
	if passed != 1 || stale != 1 {
		t.Fatalf("activation race: passed=%d stale=%d", passed, stale)
	}
	c, err := other.LogicalConversation(t.Context(), "target-machine", "target-chat")
	if err != nil || c == nil {
		t.Fatalf("restart/alias lookup: %+v %v", c, err)
	}
	active, ok := c.Active()
	if !ok || active.ID != "second" || active.Offset != 100 || c.Epoch != 2 || c.History != "source-one" || c.MachineID != "root-machine" || c.SessionID != "root-chat" {
		t.Fatalf("activation changed public identity: %+v", c)
	}
	if c.Segments[0].ClosePending {
		t.Fatal("source closed before the first accepted turn")
	}
	if l, _, err := d.AcquireConversationLease(t.Context(), ConversationLeaseRequest{Machine: c.MachineID, Session: c.SessionID, Epoch: 1, Kind: LeaseSend, Holder: "test", TTL: time.Minute}); l != nil || !(errors.Is(err, ErrConversationEpoch) || errors.Is(err, ErrConversationSwitchBusy)) {
		t.Fatalf("stale writer got a lease: %+v %v", l, err)
	}
	if err := d.ResolveConversationSwitch(t.Context(), c.MachineID, c.SessionID, op.OperationID, "accepted", ""); err != nil {
		t.Fatal(err)
	}
	c, err = d.LogicalConversation(t.Context(), c.MachineID, c.SessionID)
	if err != nil || !c.Segments[0].ClosePending || c.Switch != nil {
		t.Fatalf("source not retired after acceptance: %+v %v", c, err)
	}
}

func TestLogicalConversationFirstTurnRejectionRestoresSourceAtNewEpoch(t *testing.T) {
	d, _ := historyDB(t)
	op := prepareLogicalSwitch(t, d)
	ctx := t.Context()
	if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
		t.Fatal(err)
	}
	before, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.ResolveConversationSwitch(ctx, "root-machine", "root-chat", op.OperationID, "rejected", "fake policy refusal"); err != nil {
		t.Fatal(err)
	}
	c, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}
	if c.History == before.History || c.ProjectionVersion != before.ProjectionVersion+1 {
		t.Fatalf("rollback retained the abandoned target projection: before=%+v after=%+v", before, c)
	}
	a, ok := c.Active()
	if !ok || a.ID != "first" || a.FrozenEnd != nil || c.Epoch != 3 || c.Segments[1].State != "abandoned" || !c.Segments[1].ClosePending {
		t.Fatalf("rollback reused an epoch or lost source: %+v", c)
	}
	op.OperationID = "next-switch"
	op.ExpectedEpoch = 3
	if err := d.BeginConversationSwitch(ctx, c.MachineID, c.SessionID, op); err != nil {
		t.Fatal(err)
	}
	if err := d.PrepareConversationSegment(ctx, c.MachineID, c.SessionID, op.OperationID, logwire.Segment{ID: "third", MachineID: "target-machine", SessionID: "next-chat", Engine: "agy"}, SegmentRoute{}, 110); err != nil {
		t.Fatal(err)
	}
	c, err = d.LogicalConversation(ctx, c.MachineID, c.SessionID)
	if err != nil || c.Segments[2].Ordinal != 3 || c.Segments[2].Offset != 110 {
		t.Fatalf("reused abandoned ordinal: %+v %v", c, err)
	}
}

// An idle acceptance keeps the prepared handoff for the conversation's next input, which no queued input carried; that
// input's acceptance uses it up, and a later switch's acceptance discards one still kept (#14488).
func TestLogicalConversationIdleAcceptanceKeepsHandoffForNextInput(t *testing.T) {
	d, _ := historyDB(t)
	op := prepareLogicalSwitch(t, d)
	ctx := t.Context()
	pending := func(segment string) string {
		t.Helper()
		raw, err := d.ConversationPendingHandoff(ctx, "root-machine", "root-chat", segment)
		if err != nil {
			t.Fatal(err)
		}
		if raw == nil {
			return ""
		}
		var h struct {
			Summary string `json:"summary"`
		}
		if err := json.Unmarshal(raw, &h); err != nil {
			t.Fatal(err)
		}
		return h.Summary
	}
	if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
		t.Fatal(err)
	}
	if got := pending("second"); got != "" {
		t.Fatalf("kept before the switch was accepted: %q", got)
	}
	if accepted, err := d.AcceptIdleConversationSwitch(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil || !accepted {
		t.Fatalf("idle acceptance: %v %v", accepted, err)
	}
	c, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil || c.Switch != nil || c.Epoch != 2 || !c.Segments[0].ClosePending {
		t.Fatalf("idle acceptance did not settle the switch: %+v %v", c, err)
	}
	if got := pending("second"); got != "fake compaction result" {
		t.Fatalf("the handoff was not kept for the next input: %q", got)
	}
	if got := pending("first"); got != "" {
		t.Fatalf("kept for a retired segment: %q", got)
	}

	// The next input carries it; accepting that input uses it up.
	if err := d.EnqueueConversationInput(ctx, "root-machine", "root-chat", "next-input", 2, json.RawMessage(`{"text":"next words"}`)); err != nil {
		t.Fatal(err)
	}
	row, err := d.ClaimConversationInput(ctx, "root-machine", "root-chat", 2)
	if err != nil || row == nil || row.ClientMsgID != "next-input" {
		t.Fatalf("claim: %+v %v", row, err)
	}
	if got := pending("second"); got == "" {
		t.Fatal("discarded before the input was accepted")
	}
	if err := d.ResolveConversationDelivery(ctx, "root-machine", "root-chat", "next-input", 2, "", "accepted"); err != nil {
		t.Fatal(err)
	}
	if got := pending("second"); got != "" {
		t.Fatalf("kept after the input that carried it: %q", got)
	}

	// One kept by an idle acceptance and never used goes with the next switch's acceptance.
	next := ConversationSwitch{OperationID: "switch-two", ExpectedEpoch: 2, SourceSegment: "second", Request: json.RawMessage(`{"launcher":"fake-other"}`)}
	if err := d.BeginConversationSwitch(ctx, "root-machine", "root-chat", next); err != nil {
		t.Fatal(err)
	}
	if err := d.PutConversationHandoff(ctx, "root-machine", "root-chat", next.OperationID, json.RawMessage(`{"summary":"second summary"}`)); err != nil {
		t.Fatal(err)
	}
	if err := d.PrepareConversationSegment(ctx, "root-machine", "root-chat", next.OperationID, logwire.Segment{ID: "third", MachineID: "target-machine", SessionID: "third-chat", Engine: "claude"}, SegmentRoute{}, 120); err != nil {
		t.Fatal(err)
	}
	if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", next.OperationID, 2); err != nil {
		t.Fatal(err)
	}
	if accepted, err := d.AcceptIdleConversationSwitch(ctx, "root-machine", "root-chat", next.OperationID, 2); err != nil || !accepted {
		t.Fatalf("second idle acceptance: %v %v", accepted, err)
	}
	if got := pending("third"); got != "second summary" {
		t.Fatalf("second handoff: %q", got)
	}
	last := ConversationSwitch{OperationID: "switch-three", ExpectedEpoch: 3, SourceSegment: "third", Request: json.RawMessage(`{"launcher":"fake-last"}`)}
	if err := d.BeginConversationSwitch(ctx, "root-machine", "root-chat", last); err != nil {
		t.Fatal(err)
	}
	if err := d.PutConversationHandoff(ctx, "root-machine", "root-chat", last.OperationID, json.RawMessage(`{"summary":"third summary"}`)); err != nil {
		t.Fatal(err)
	}
	if err := d.PrepareConversationSegment(ctx, "root-machine", "root-chat", last.OperationID, logwire.Segment{ID: "fourth", MachineID: "target-machine", SessionID: "fourth-chat", Engine: "codex"}, SegmentRoute{}, 130); err != nil {
		t.Fatal(err)
	}
	if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", last.OperationID, 3); err != nil {
		t.Fatal(err)
	}
	if err := d.ResolveConversationSwitch(ctx, "root-machine", "root-chat", last.OperationID, "accepted", ""); err != nil {
		t.Fatal(err)
	}
	if got := pending("third"); got != "" {
		t.Fatalf("a retired target kept its handoff: %q", got)
	}
	if got := pending("fourth"); got != "" {
		t.Fatalf("a switch accepted with its first input kept its handoff: %q", got)
	}
}

func TestLogicalConversationQueueRetainsInputIdentityAndInDoubtFence(t *testing.T) {
	d, url := historyDB(t)
	op := prepareLogicalSwitch(t, d)
	ctx := t.Context()
	payload := json.RawMessage(`{"text":"same words","client_msg_id":"input-one"}`)
	for range 2 {
		if err := d.EnqueueConversationInput(ctx, "root-machine", "root-chat", "input-one", 1, payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.EnqueueConversationInput(ctx, "root-machine", "root-chat", "input-two", 1, json.RawMessage(`{"text":"same words","client_msg_id":"input-two"}`)); err != nil {
		t.Fatal(err)
	}
	if row, err := d.ClaimConversationInput(ctx, "root-machine", "root-chat", 1); err != nil || row != nil {
		t.Fatalf("input escaped preparation: %+v %v", row, err)
	}
	if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
		t.Fatal(err)
	}
	row, err := d.ClaimConversationInput(ctx, "root-machine", "root-chat", 2)
	if err != nil || row == nil || row.ClientMsgID != "input-one" || string(row.Payload) != string(payload) {
		t.Fatalf("input identity changed %+v %v", row, err)
	}
	restarted, err := Open(ctx, url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if row, err := restarted.ClaimConversationInput(ctx, "root-machine", "root-chat", 2); err != nil || row != nil {
		t.Fatalf("restart repeated a sending turn %+v %v", row, err)
	}
	if err := d.ResolveConversationInput(ctx, "root-machine", "root-chat", "input-one", "in_doubt"); err != nil {
		t.Fatal(err)
	}
	if row, err := restarted.ClaimConversationInput(ctx, "root-machine", "root-chat", 2); err != nil || row != nil {
		t.Fatalf("in-doubt head was overtaken %+v %v", row, err)
	}
	if err := d.ResolveConversationInput(ctx, "root-machine", "root-chat", "input-one", "accepted"); err != nil {
		t.Fatal(err)
	}
	row, err = d.ClaimConversationInput(ctx, "root-machine", "root-chat", 2)
	if err != nil || row == nil || row.ClientMsgID != "input-two" {
		t.Fatalf("distinct repeated input lost %+v %v", row, err)
	}
}

func TestLogicalConversationFrozenBackfillAndGeneration(t *testing.T) {
	d, _ := historyDB(t)
	op := prepareLogicalSwitch(t, d)
	ctx := t.Context()
	if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
		t.Fatal(err)
	}
	before, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}
	// Backfill and metadata appends keep the same source generation and offsets.
	for range 3 {
		if err = d.ObserveConversationSource(ctx, "root-machine", "root-chat", "source-one"); err != nil {
			t.Fatal(err)
		}
	}
	if err = d.ObserveConversationRevision(ctx, "root-machine", "root-chat", 999); err != nil {
		t.Fatal(err)
	}
	after, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}
	if after.History != before.History || after.Segments[1].Offset != 100 || after.Revision != before.Revision {
		t.Fatalf("retired metadata rewrote projection: %+v", after)
	}
	if err = d.ObserveConversationSource(ctx, "root-machine", "root-chat", "rewritten-source"); err != nil {
		t.Fatal(err)
	}
	after, err = d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}
	if after.History == before.History || after.ProjectionVersion != 1 || after.Segments[1].Offset != 100 {
		t.Fatalf("real rewrite not invalidated: %+v", after)
	}
}

func TestLogicalConversationOverflowAndInteractionFence(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	if err := d.AdoptConversation(ctx, "m", "s", "one", "claude", "h"); err != nil {
		t.Fatal(err)
	}
	if err := d.PutConversationInteraction(ctx, "approval", "m", "s", "m", "s", 1); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertInteraction(ctx, proto.Interaction{ID: "approval", MachineID: "m", SessionID: "s", Kind: proto.IxPermission, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	op := ConversationSwitch{OperationID: "op", ExpectedEpoch: 1, SourceSegment: "one", Request: json.RawMessage(`{}`)}
	if err := d.BeginConversationSwitch(ctx, "m", "s", op); !errors.Is(err, ErrConversationSwitchBusy) {
		t.Fatalf("pending approval passed switch: %v", err)
	}
	if err := d.FinishConversationInteraction(ctx, "approval"); err != nil {
		t.Fatal(err)
	}
	if err := d.FinishInteraction(ctx, "approval", "cancelled", nil); err != nil {
		t.Fatal(err)
	}
	if err := d.BeginConversationSwitch(ctx, "m", "s", op); err != nil {
		t.Fatal(err)
	}
	target := logwire.Segment{ID: "two", MachineID: "m2", SessionID: "s2", Engine: "pi"}
	if err := d.PrepareConversationSegment(ctx, "m", "s", "op", target, SegmentRoute{}, logread.MaxLogicalSeq); !errors.Is(err, logread.ErrSequenceOverflow) {
		t.Fatalf("overflow accepted: %v", err)
	}
	c, err := d.LogicalConversation(ctx, "m", "s")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Segments) != 1 || c.Segments[0].FrozenEnd != nil {
		t.Fatal("failed preparation partially committed")
	}
}

func TestLogicalConversationDeletionCascadesAndKeepsOnlyClosureIdentity(t *testing.T) {
	d, _ := historyDB(t)
	op := prepareLogicalSwitch(t, d)
	ctx := t.Context()
	if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
		t.Fatal(err)
	}
	for _, key := range [][2]string{{"root-machine", "root-chat"}, {"target-machine", "target-chat"}} {
		if err := d.PutConversationPage(ctx, ConversationPage{MachineID: key[0], SessionID: key[1], History: "h", ThroughSeq: 1, Tail: true, Items: []proto.Item{historyItem("secret", 1, "private conversation content")}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.PutConversationDeletion(ctx, "root-machine", "root-chat", json.RawMessage(`{"machine_id":"root-machine","session_id":"root-chat"}`)); err != nil {
		t.Fatal(err)
	}
	if c, err := d.LogicalConversation(ctx, "target-machine", "target-chat"); err != nil || c != nil {
		t.Fatalf("deleted mapping retained: %+v %v", c, err)
	}
	for _, key := range [][2]string{{"root-machine", "root-chat"}, {"target-machine", "target-chat"}} {
		if h, err := d.ConversationHistory(ctx, key[0], key[1]); err != nil || h != nil {
			t.Fatalf("physical content survived: %+v %v", h, err)
		}
		if _, deleted, err := d.ConversationDeletion(ctx, key[0], key[1]); err != nil || !deleted {
			t.Fatalf("physical resurrection unfenced: %v", err)
		}
	}
	closures, err := d.ConversationClosures(ctx)
	if err != nil || len(closures) != 2 {
		t.Fatalf("offline closures: %+v %v", closures, err)
	}
}

func TestLogicalInteractionReservationSurvivesRestartWithoutBlockingForever(t *testing.T) {
	d, url := historyDB(t)
	ctx := t.Context()
	if err := d.AdoptConversation(ctx, "m", "s", "one", "claude", "h"); err != nil {
		t.Fatal(err)
	}
	ix := proto.Interaction{ID: "reserved-card", MachineID: "physical", SessionID: "private", Kind: "permission", CreatedAt: time.Now(), Summary: "raw title", NoExpiry: true}
	if _, err := d.CheckConversationEpoch(ctx, "m", "s", 1); err != nil {
		t.Fatal(err)
	}
	if err := d.ReserveConversationInteraction(ctx, ix, "m", "s", "m", "s", 1); err != nil {
		t.Fatal(err)
	}
	stored, err := d.InteractionRecord(ctx, ix.ID)
	if err != nil || stored != nil {
		t.Fatalf("reservation persisted unvalidated content: %+v %v", stored, err)
	}
	// The ordinary sanitized publication is durable; releasing only its request
	// reservation must not clear the actual pending approval.
	ix.MachineID, ix.SessionID, ix.Summary, ix.NoExpiry = "m", "s", "sanitized card", false
	if err = d.InsertInteraction(ctx, ix); err != nil {
		t.Fatal(err)
	}
	op := ConversationSwitch{OperationID: "switch", ExpectedEpoch: 1, SourceSegment: "one", Request: json.RawMessage(`{}`)}
	if err = d.BeginConversationSwitch(ctx, "m", "s", op); !errors.Is(err, ErrConversationSwitchBusy) {
		t.Fatalf("pending card allowed activation: %v", err)
	}
	// Releasing a request's reservation does not settle its durable card. Another
	// manager must still see the real pending approval before switching.
	if err = d.FinishConversationInteraction(ctx, ix.ID); err != nil {
		t.Fatal(err)
	}
	if err = d.BeginConversationSwitch(ctx, "m", "s", op); !errors.Is(err, ErrConversationSwitchBusy) {
		t.Fatalf("live durable card ignored: %v", err)
	}
	restarted, err := Open(ctx, url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if _, _, err = restarted.ExpireStaleInteractions(ctx); err != nil {
		t.Fatal(err)
	}
	if err = restarted.BeginConversationSwitch(ctx, "m", "s", op); err != nil {
		t.Fatalf("cancelled restart card blocked switch: %v", err)
	}
}

func TestLogicalUnpublishedApprovalDoesNotRemainPending(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	if err := d.AdoptConversation(ctx, "m", "s", "one", "claude", "h"); err != nil {
		t.Fatal(err)
	}
	ix := proto.Interaction{ID: "unpublished", MachineID: "m", SessionID: "s", Kind: proto.IxPermission, CreatedAt: time.Now(), Summary: "untrusted", OwnerProposal: true, NoExpiry: true}
	if err := d.ReserveConversationInteraction(ctx, ix, "m", "s", "m", "s", 1); err != nil {
		t.Fatal(err)
	}
	stored, err := d.InteractionRecord(ctx, ix.ID)
	if err != nil || stored != nil {
		t.Fatalf("raw node capabilities persisted: %+v %v", stored, err)
	}
	if err = d.FinishConversationInteraction(ctx, ix.ID); err != nil {
		t.Fatal(err)
	}
	if err = d.BeginConversationSwitch(ctx, "m", "s", ConversationSwitch{OperationID: "switch", ExpectedEpoch: 1, SourceSegment: "one", Request: json.RawMessage(`{}`)}); err != nil {
		t.Fatalf("unpublished reservation blocked switching: %v", err)
	}
}

func TestPutConversationInteractionReactivatesMatchingRouteAndFencesConflict(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	if err := d.AdoptConversation(ctx, "m", "s", "one", "claude", "h"); err != nil {
		t.Fatal(err)
	}
	if err := d.PutConversationInteraction(ctx, "card", "m", "s", "m", "s", 1); err != nil {
		t.Fatal(err)
	}
	if err := d.FinishConversationInteraction(ctx, "card"); err != nil {
		t.Fatal(err)
	}
	var pending bool
	if err := d.pool.QueryRow(ctx, `SELECT pending FROM conversation_interaction_routes WHERE interaction_id=$1`, "card").Scan(&pending); err != nil || pending {
		t.Fatalf("after finish: pending=%v err=%v, want false", pending, err)
	}
	// A mismatched epoch/segment conflict must fail without flipping pending back to true.
	if err := d.PutConversationInteraction(ctx, "card", "m", "s", "m", "other-seg", 2); !errors.Is(err, ErrConversationEpoch) {
		t.Fatalf("conflicting route err = %v, want ErrConversationEpoch", err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT pending FROM conversation_interaction_routes WHERE interaction_id=$1`, "card").Scan(&pending); err != nil || pending {
		t.Fatalf("after conflicting upsert: pending=%v err=%v, want false", pending, err)
	}
	// Re-reserving the exact same route and epoch reactivates pending = true.
	if err := d.PutConversationInteraction(ctx, "card", "m", "s", "m", "s", 1); err != nil {
		t.Fatalf("matching route re-reserve err = %v", err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT pending FROM conversation_interaction_routes WHERE interaction_id=$1`, "card").Scan(&pending); err != nil || !pending {
		t.Fatalf("after matching re-reserve: pending=%v err=%v, want true", pending, err)
	}
}

func TestLogicalRoutesDoNotChangeHubOnlyStores(t *testing.T) {
	d, url := historyDB(t)
	ctx := t.Context()
	if err := d.AdoptConversation(ctx, "m", "s", "one", "claude", "h"); err != nil {
		t.Fatal(err)
	}
	if err := d.PutConversationInteraction(ctx, "card", "m", "s", "m", "s", 1); err != nil {
		t.Fatal(err)
	}
	hub, err := Open(ctx, url, HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	if route, err := hub.ConversationInteraction(ctx, "card"); err != nil || route != nil {
		t.Fatalf("hub store consulted manager routes: %+v %v", route, err)
	}
	if err := hub.FinishConversationInteraction(ctx, "card"); err != nil {
		t.Fatal(err)
	}
}

func TestLogicalConversationPreDispatchCleanupIsEpochFenced(t *testing.T) {
	d, _ := historyDB(t)
	op := prepareLogicalSwitch(t, d)
	ctx := t.Context()
	if err := d.EnqueueConversationInput(ctx, "root-machine", "root-chat", "not-dispatched", 1, json.RawMessage(`{"text":"continue"}`)); err != nil {
		t.Fatal(err)
	}
	if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
		t.Fatal(err)
	}
	first, err := d.ClaimConversationInput(ctx, "root-machine", "root-chat", 2)
	if err != nil || first == nil {
		t.Fatalf("claim: %+v %v", first, err)
	}
	if err := d.RequeueConversationInput(ctx, "root-machine", "root-chat", first.ClientMsgID, 1, ""); !errors.Is(err, ErrConversationEpoch) {
		t.Fatalf("stale cleanup: %v", err)
	}
	if row, err := d.ClaimConversationInput(ctx, "root-machine", "root-chat", 2); err != nil || row != nil {
		t.Fatalf("stale cleanup repeated input: %+v %v", row, err)
	}
	// A failed rollback must not expose a requeued head between transactions.
	if err := d.RequeueConversationInput(ctx, "root-machine", "root-chat", first.ClientMsgID, 2, "missing-operation"); err == nil {
		t.Fatal("unknown rollback committed cleanup")
	}
	if row, err := d.ClaimConversationInput(ctx, "root-machine", "root-chat", 2); err != nil || row != nil {
		t.Fatalf("failed rollback exposed unsent head: %+v %v", row, err)
	}
	if err := d.RequeueConversationInput(ctx, "root-machine", "root-chat", first.ClientMsgID, 2, ""); err != nil {
		t.Fatal(err)
	}
	if row, err := d.ClaimConversationInput(ctx, "root-machine", "root-chat", 2); err != nil || row == nil || row.ClientMsgID != first.ClientMsgID || row.Position != first.Position {
		t.Fatalf("local recovery lost queue identity: %+v %v", row, err)
	}
}

func TestLogicalDeliveryFailureCannotReleaseNextInputBeforeRollback(t *testing.T) {
	d, _ := historyDB(t)
	op := prepareLogicalSwitch(t, d)
	ctx := t.Context()
	for _, id := range []string{"first", "second"} {
		if err := d.EnqueueConversationInput(ctx, "root-machine", "root-chat", id, 1, json.RawMessage(`{"text":"continue"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
		t.Fatal(err)
	}
	first, err := d.ClaimConversationInput(ctx, "root-machine", "root-chat", 2)
	if err != nil || first == nil {
		t.Fatalf("claim: %+v %v", first, err)
	}
	// Make the switch write fail after the input write. Both must roll back;
	// otherwise another manager could send the second input to the wrong engine.
	if _, err := d.pool.Exec(ctx, `CREATE FUNCTION reject_test_switch_outcome() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fake switch write failure'; END; $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `CREATE TRIGGER reject_test_switch_outcome BEFORE UPDATE ON conversation_switches FOR EACH ROW WHEN (NEW.phase='rejected') EXECUTE FUNCTION reject_test_switch_outcome()`); err != nil {
		t.Fatal(err)
	}
	if err := d.ResolveConversationDelivery(ctx, "root-machine", "root-chat", first.ClientMsgID, 2, op.OperationID, "rejected"); err == nil {
		t.Fatal("fake switch failure was hidden")
	}
	pending, err := d.ConversationUnresolvedInput(ctx, "root-machine", "root-chat")
	if err != nil || pending == nil || pending.ClientMsgID != first.ClientMsgID || pending.State != "sending" {
		t.Fatalf("input receipt committed without rollback: %+v %v", pending, err)
	}
	if row, err := d.ClaimConversationInput(ctx, "root-machine", "root-chat", 2); err != nil || row != nil {
		t.Fatalf("second input escaped before rollback: %+v %v", row, err)
	}
	if _, err := d.pool.Exec(ctx, `DROP TRIGGER reject_test_switch_outcome ON conversation_switches`); err != nil {
		t.Fatal(err)
	}
	if err := d.ResolveConversationDelivery(ctx, "root-machine", "root-chat", first.ClientMsgID, 2, op.OperationID, "rejected"); err != nil {
		t.Fatal(err)
	}
	c, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil || c.Epoch != 3 || c.Switch != nil {
		t.Fatalf("forward rollback: %+v %v", c, err)
	}
	row, err := d.ClaimConversationInput(ctx, "root-machine", "root-chat", 3)
	if err != nil || row == nil || row.ClientMsgID != first.ClientMsgID {
		t.Fatalf("first unsent message lost its queue position: %+v %v", row, err)
	}
	if err := d.ResolveConversationDelivery(ctx, "root-machine", "root-chat", first.ClientMsgID, 2, "", "accepted"); !errors.Is(err, ErrConversationEpoch) {
		t.Fatalf("stale receipt changed recovered input: %v", err)
	}
}

func TestConcurrentAdoptionThroughPhysicalAliasesCreatesOnlyOneRoot(t *testing.T) {
	d, url := historyDB(t)
	other, err := Open(t.Context(), url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	start := make(chan struct{})
	results := make(chan error, 2)
	for i, database := range []*DB{d, other} {
		go func(i int, database *DB) {
			<-start
			machine, segment := "former-device", "former-segment"
			if i == 1 {
				machine, segment = "current-device", "current-segment"
			}
			results <- database.AdoptConversationAliases(t.Context(), machine, "same-chat", segment, "claude", "history", []string{"former-device", "current-device"})
		}(i, database)
	}
	close(start)
	passed, stale := 0, 0
	for range 2 {
		err := <-results
		if err == nil {
			passed++
		} else if errors.Is(err, ErrConversationEpoch) || errors.Is(err, ErrConversationSwitchBusy) {
			stale++
		} else {
			t.Fatal(err)
		}
	}
	if passed != 1 || stale != 1 {
		t.Fatalf("adoption race: passed=%d stale=%d", passed, stale)
	}
	var roots int
	if err := d.pool.QueryRow(t.Context(), `SELECT count(*) FROM logical_conversations WHERE session_id='same-chat'`).Scan(&roots); err != nil || roots != 1 {
		t.Fatalf("roots=%d err=%v", roots, err)
	}
}

// Registration-time adoption can race with a list, a topic action and a history retry. Same identity and history
// must produce one root and one active segment, and a later repeated call must not add another.
func TestConcurrentAdoptionOfSameSpaceConversationIsIdempotent(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	const callers = 8
	start := make(chan struct{})
	errs := make(chan error, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- d.AdoptConversationAliases(ctx, "server", "space-chat", "segment-first", "claude", "generation", nil)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent adopt: %v", err)
		}
	}
	if err := d.AdoptConversationAliases(ctx, "server", "space-chat", "segment-second", "claude", "generation", nil); err != nil {
		t.Fatalf("repeat adopt: %v", err)
	}
	var roots, segments int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM logical_conversations WHERE machine_id='server' AND session_id='space-chat'`).Scan(&roots); err != nil {
		t.Fatal(err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM conversation_segments WHERE logical_machine='server' AND logical_session='space-chat'`).Scan(&segments); err != nil {
		t.Fatal(err)
	}
	if roots != 1 || segments != 1 {
		t.Fatalf("roots=%d segments=%d, want 1 and 1", roots, segments)
	}
}

func TestAliasDeletionPreventsAdoptionUnderAnotherDeviceName(t *testing.T) {
	d, _ := historyDB(t)
	if err := d.PutConversationDeletion(t.Context(), "former-device", "deleted-chat", json.RawMessage(`{"session_id":"deleted-chat"}`)); err != nil {
		t.Fatal(err)
	}
	err := d.AdoptConversationAliases(t.Context(), "current-device", "deleted-chat", "first", "claude", "history", []string{"former-device"})
	if !errors.Is(err, ErrConversationDeleted) {
		t.Fatalf("adopted deleted alias: %v", err)
	}
}

func TestConversationInputReceiptLegacyRouteConflict(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	prepareLogicalSwitch(t, d)
	legacy := json.RawMessage(`{"method":"assistant.send","params":{"once_id":"same","text":"hello","launcher":"old"}}`)
	canonical := json.RawMessage(`{"method":"assistant.send","params":{"once_id":"same","text":"hello"}}`)
	if err := d.EnqueueConversationInput(ctx, "root-machine", "root-chat", "legacy", 1, legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ConversationInputReceipt(ctx, "root-machine", "root-chat", "legacy", canonical); !errors.Is(err, ErrMessageIdentityReused) {
		t.Fatalf("legacy receipt conflict = %v", err)
	}
	enqueue := WithConversationInputIdentity(ctx, canonical)
	if err := d.EnqueueConversationInput(enqueue, "root-machine", "root-chat", "legacy", 1, legacy); !errors.Is(err, ErrMessageIdentityReused) {
		t.Fatalf("concurrent enqueue conflict = %v", err)
	}
	if err := d.EnqueueConversationInput(enqueue, "root-machine", "root-chat", "new", 1, legacy); err != nil {
		t.Fatal(err)
	}
	if state, err := d.ConversationInputReceipt(ctx, "root-machine", "root-chat", "new", canonical); err != nil || state == "" {
		t.Fatalf("canonical receipt = %q, %v", state, err)
	}
	var stored []byte
	if err := d.pool.QueryRow(ctx, `SELECT payload FROM conversation_inputs WHERE client_msg_id='new'`).Scan(&stored); err != nil || string(stored) != string(legacy) {
		t.Fatalf("dispatch payload = %s, %v", stored, err)
	}
}

func TestAcceptedInputKeepsOnlyDigestAndCannotReplayAfterPayloadCleanup(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	op := prepareLogicalSwitch(t, d)
	payload := json.RawMessage(`{"text":"private input","params":{"supervision_instructions":"private role"}}`)
	if err := d.EnqueueConversationInput(ctx, "root-machine", "root-chat", "receipt", 1, payload); err != nil {
		t.Fatal(err)
	}
	if err := d.PutConversationHandoff(ctx, "root-machine", "root-chat", op.OperationID, json.RawMessage(`{"text":"private handoff"}`)); err != nil {
		t.Fatal(err)
	}
	if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
		t.Fatal(err)
	}
	if row, err := d.ClaimConversationInput(ctx, "root-machine", "root-chat", 2); err != nil || row == nil {
		t.Fatalf("claim: %+v %v", row, err)
	}
	var before []byte
	if err := d.pool.QueryRow(ctx, `SELECT handoff FROM conversation_switches WHERE operation_id=$1`, op.OperationID).Scan(&before); err != nil || len(before) == 0 {
		t.Fatalf("fixture has no handoff to clean: %q %v", before, err)
	}
	if err := d.ResolveConversationDelivery(ctx, "root-machine", "root-chat", "receipt", 2, op.OperationID, "accepted"); err != nil {
		t.Fatal(err)
	}
	var raw, hash []byte
	if err := d.pool.QueryRow(ctx, `SELECT payload,payload_hash FROM conversation_inputs WHERE client_msg_id='receipt'`).Scan(&raw, &hash); err != nil || string(raw) != "{}" || len(hash) != 32 {
		t.Fatalf("content retained: %q hash=%d %v", raw, len(hash), err)
	}
	var handoff []byte
	if err := d.pool.QueryRow(ctx, `SELECT handoff FROM conversation_switches WHERE operation_id=$1`, op.OperationID).Scan(&handoff); err != nil || len(handoff) != 0 {
		t.Fatalf("handoff retained: %q %v", handoff, err)
	}
	if state, err := d.ConversationInputReceipt(ctx, "root-machine", "root-chat", "receipt", payload); err != nil || state != "accepted" {
		t.Fatalf("receipt: %s %v", state, err)
	}
	if err := d.EnqueueConversationInput(ctx, "root-machine", "root-chat", "receipt", 2, payload); err != nil {
		t.Fatalf("same input after cleanup: %v", err)
	}
	if _, err := d.ConversationInputReceipt(ctx, "root-machine", "root-chat", "receipt", json.RawMessage(`{"text":"different"}`)); !errors.Is(err, ErrMessageIdentityReused) {
		t.Fatalf("reused identity changed content: %v", err)
	}
}

func TestConversationSegmentDispatched(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	op := prepareLogicalSwitch(t, d)
	if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
		t.Fatal(err)
	}
	// Earlier-epoch accepted inputs belong to seg-one, not the freshly activated seg-two.
	payload1 := json.RawMessage(`{"text":"before switch"}`)
	if err := d.EnqueueConversationInput(ctx, "root-machine", "root-chat", "old-turn", 2, payload1); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE conversation_inputs SET epoch=1,state='accepted' WHERE client_msg_id='old-turn'`); err != nil {
		t.Fatal(err)
	}
	// A merely queued input at epoch 2 has not yet been dispatched to seg-two.
	payload2 := json.RawMessage(`{"text":"queued only"}`)
	if err := d.EnqueueConversationInput(ctx, "root-machine", "root-chat", "queued-turn", 2, payload2); err != nil {
		t.Fatal(err)
	}
	if dispatched, err := d.ConversationSegmentDispatched(ctx, "root-machine", "root-chat", "second"); err != nil || dispatched {
		t.Fatalf("fresh 0-turn segment with only queued input reported dispatched=%v err=%v", dispatched, err)
	}
	// Root segment (no switch targeting it) fails closed.
	if dispatched, err := d.ConversationSegmentDispatched(ctx, "root-machine", "root-chat", "first"); err != nil || !dispatched {
		t.Fatalf("root segment without switch targeting it should fail closed: dispatched=%v err=%v", dispatched, err)
	}
	// Claiming the input marks it sending at epoch >= expected_epoch + 1 -> dispatched=true.
	if row, err := d.ClaimConversationInput(ctx, "root-machine", "root-chat", 2); err != nil || row == nil {
		t.Fatalf("claim: %+v %v", row, err)
	}
	if dispatched, err := d.ConversationSegmentDispatched(ctx, "root-machine", "root-chat", "second"); err != nil || !dispatched {
		t.Fatalf("segment with sending input should report dispatched=true: dispatched=%v err=%v", dispatched, err)
	}
	if err := d.ResolveConversationDelivery(ctx, "root-machine", "root-chat", "queued-turn", 2, op.OperationID, "accepted"); err != nil {
		t.Fatal(err)
	}
	if dispatched, err := d.ConversationSegmentDispatched(ctx, "root-machine", "root-chat", "second"); err != nil || !dispatched {
		t.Fatalf("segment with accepted input should report dispatched=true: dispatched=%v err=%v", dispatched, err)
	}
}

func TestMarkConversationSegmentDispatchedPersistsWithoutInputs(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	op := prepareLogicalSwitch(t, d)
	if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
		t.Fatal(err)
	}
	if dispatched, err := d.ConversationSegmentDispatched(ctx, "root-machine", "root-chat", "second"); err != nil || dispatched {
		t.Fatalf("fresh active segment reported dispatched=%v err=%v", dispatched, err)
	}
	if err := d.MarkConversationSegmentDispatched(ctx, "root-machine", "root-chat", "first"); !errors.Is(err, ErrConversationEpoch) {
		t.Fatalf("marking retired segment did not fail with ErrConversationEpoch: %v", err)
	}
	if err := d.MarkConversationSegmentDispatched(ctx, "root-machine", "root-chat", "second"); err != nil {
		t.Fatalf("MarkConversationSegmentDispatched: %v", err)
	}
	if dispatched, err := d.ConversationSegmentDispatched(ctx, "root-machine", "root-chat", "second"); err != nil || !dispatched {
		t.Fatalf("directly marked segment reported dispatched=%v err=%v", dispatched, err)
	}
	if dispatched, err := d.ConversationSegmentDispatched(ctx, "root-machine", "root-chat", "missing-seg"); err != nil || !dispatched {
		t.Fatalf("unknown segment should fail closed: dispatched=%v err=%v", dispatched, err)
	}
}

func TestClaimConversationInputSkipsLockWithoutPendingInput(t *testing.T) {
	d, url := historyDB(t)
	ctx := t.Context()
	op := prepareLogicalSwitch(t, d)
	if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
		t.Fatal(err)
	}
	other, err := Open(ctx, url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()

	// Active switch with 0 pending inputs: ClaimConversationInput must not take FOR UPDATE NOWAIT.
	tx, err := other.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var epoch int64
	if err := tx.QueryRow(ctx, `SELECT epoch FROM logical_conversations WHERE machine_id='root-machine' AND session_id='root-chat' FOR UPDATE`).Scan(&epoch); err != nil {
		t.Fatal(err)
	}
	if row, err := d.ClaimConversationInput(ctx, "root-machine", "root-chat", 2); err != nil || row != nil {
		t.Fatalf("active idle claim collided with row lock: row=%+v err=%v", row, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// Post-acceptance close_pending=true with 0 pending inputs: ClaimConversationInput must not collide
	// with BeginConversationSwitch's FOR UPDATE NOWAIT, while BeginConversationSwitch preserves its NOWAIT fence.
	accepted, err := d.AcceptIdleConversationSwitch(ctx, "root-machine", "root-chat", op.OperationID, 1)
	if err != nil || !accepted {
		t.Fatalf("AcceptIdleConversationSwitch: accepted=%v err=%v", accepted, err)
	}
	c, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil || c == nil || c.Switch != nil || !c.Segments[0].ClosePending {
		t.Fatalf("expected retired source with close_pending=true: %+v %v", c, err)
	}
	tx, err = other.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT epoch FROM logical_conversations WHERE machine_id='root-machine' AND session_id='root-chat' FOR SHARE`).Scan(&epoch); err != nil {
		t.Fatal(err)
	}
	if row, err := d.ClaimConversationInput(ctx, "root-machine", "root-chat", 2); err != nil || row != nil {
		t.Fatalf("close_pending idle claim collided with FOR SHARE: row=%+v err=%v", row, err)
	}
	if err := d.BeginConversationSwitch(ctx, "root-machine", "root-chat", ConversationSwitch{
		OperationID: "blocked-by-share", ExpectedEpoch: 2, SourceSegment: "second", Request: json.RawMessage(`{"launcher":"other"}`),
	}); !errors.Is(err, ErrConversationSwitchBusy) {
		t.Fatalf("BeginConversationSwitch lost NOWAIT fence under FOR SHARE: %v", err)
	}
	active, ok := c.Active()
	if !ok {
		t.Fatal("missing active segment")
	}
	if err := d.ObserveConversationRevision(ctx, active.MachineID, active.SessionID, active.SourceRevision); err != nil {
		t.Fatalf("unchanged revision took NOWAIT under FOR SHARE: %v", err)
	}
	if err := d.ObserveConversationRevision(ctx, active.MachineID, active.SessionID, active.SourceRevision+1); !errors.Is(err, ErrConversationSwitchBusy) {
		t.Fatalf("changed revision lost NOWAIT under FOR SHARE: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// With a pending input, ClaimConversationInput still acquires FOR UPDATE NOWAIT and succeeds once unlocked.
	if err := d.EnqueueConversationInput(ctx, "root-machine", "root-chat", "queued-1", 2, json.RawMessage(`{"text":"hello"}`)); err != nil {
		t.Fatal(err)
	}
	tx, err = other.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT epoch FROM logical_conversations WHERE machine_id='root-machine' AND session_id='root-chat' FOR SHARE`).Scan(&epoch); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ClaimConversationInput(ctx, "root-machine", "root-chat", 2); !errors.Is(err, ErrConversationSwitchBusy) {
		t.Fatalf("pending claim lost NOWAIT under FOR SHARE: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	row, err := d.ClaimConversationInput(ctx, "root-machine", "root-chat", 2)
	if err != nil || row == nil || row.ClientMsgID != "queued-1" {
		t.Fatalf("claim after lock release: row=%+v err=%v", row, err)
	}
}

func TestLogicalConversationSQLTimestampExtraction(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()

	insertItem := func(machine, session, itemID string, seq int, payload []byte) {
		t.Helper()
		if _, err := d.pool.Exec(ctx, `INSERT INTO conversation_histories(machine_id,session_id,history,tail_seq) VALUES($1,$2,'h-test',0) ON CONFLICT DO NOTHING`, machine, session); err != nil {
			t.Fatalf("insert history %s/%s: %v", machine, session, err)
		}
		_, err := d.pool.Exec(ctx, `INSERT INTO conversation_items(machine_id,session_id,item_id,seq,position,payload,complete,source_bytes)
		 VALUES($1,$2,$3,$4,0,$5,true,$6)`, machine, session, itemID, seq, payload, len(payload))
		if err != nil {
			t.Fatalf("insert item %s/%s: %v", session, itemID, err)
		}
	}

	// 1. Large (~60 KiB) root payload with valid RFC3339Nano timestamp.
	wantLarge := time.Date(2026, 12, 4, 12, 59, 29, 109_000_000, time.UTC)
	if err := d.AdoptConversation(ctx, "m-ts", "s-large", "seg-1", "claude", "h-large"); err != nil {
		t.Fatal(err)
	}
	largePayload := []byte(`{"id":"big","ts":"2026-12-04T12:59:29.109Z","text":"` + strings.Repeat("x", 60000) + `"}`)
	insertItem("m-ts", "s-large", "i-1", 1, largePayload)

	// 2. Invalid/non-object/non-string/NUL-escaped payloads must not fail the SQL query.
	for _, tc := range []struct {
		session string
		payload []byte
	}{
		{"s-bad-json", []byte(`not-json`)},
		{"s-array", []byte(`[1,2,3]`)},
		{"s-num-ts", []byte(`{"ts":12345}`)},
		{"s-nul-escape", []byte(`{"ts":"2026-12-04T12:59:29.109Z","text":"has \u0000 nul"}`)},
		{"s-sentinel", []byte(`{"ts":"0001-01-01T00:00:00Z"}`)},
	} {
		if err := d.AdoptConversation(ctx, "m-ts", tc.session, "seg-"+tc.session, "claude", "h-"+tc.session); err != nil {
			t.Fatal(err)
		}
		insertItem("m-ts", tc.session, "i-1", 1, tc.payload)
	}

	// 3. Segment item timestamp newer than root item timestamp wins.
	op := prepareLogicalSwitch(t, d)
	if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
		t.Fatal(err)
	}
	wantSeg := time.Date(2026, 12, 10, 8, 30, 0, 0, time.UTC)
	insertItem("root-machine", "root-chat", "i-root", 1, []byte(`{"ts":"2026-12-01T00:00:00Z"}`))
	insertItem("target-machine", "target-chat", "i-seg", 1, []byte(`{"ts":"2026-12-10T08:30:00Z"}`))

	gotLarge, err := d.LogicalConversation(ctx, "m-ts", "s-large")
	if err != nil || gotLarge == nil {
		t.Fatalf("LogicalConversation(s-large): %v, %v", gotLarge, err)
	}
	if !gotLarge.UpdatedAt.Equal(wantLarge) {
		t.Fatalf("s-large UpdatedAt = %v, want %v", gotLarge.UpdatedAt, wantLarge)
	}

	gotSwitched, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil || gotSwitched == nil {
		t.Fatalf("LogicalConversation(root-chat): %v, %v", gotSwitched, err)
	}
	if !gotSwitched.UpdatedAt.Equal(wantSeg) {
		t.Fatalf("root-chat UpdatedAt = %v, want segment ts %v", gotSwitched.UpdatedAt, wantSeg)
	}

	all, err := d.LogicalConversations(ctx)
	if err != nil {
		t.Fatalf("LogicalConversations(): %v", err)
	}
	bySession := map[string]LogicalConversation{}
	for _, c := range all {
		bySession[c.SessionID] = c
	}
	if got := bySession["s-large"].UpdatedAt; !got.Equal(wantLarge) {
		t.Fatalf("bulk s-large UpdatedAt = %v, want %v", got, wantLarge)
	}
	if got := bySession["root-chat"].UpdatedAt; !got.Equal(wantSeg) {
		t.Fatalf("bulk root-chat UpdatedAt = %v, want %v", got, wantSeg)
	}
	for _, zeroSession := range []string{"s-bad-json", "s-array", "s-num-ts", "s-nul-escape", "s-sentinel"} {
		if c, ok := bySession[zeroSession]; !ok || !c.UpdatedAt.IsZero() {
			t.Fatalf("bulk %s: ok=%v UpdatedAt=%v, want ok=true zero time", zeroSession, ok, c.UpdatedAt)
		}
	}
}

func TestConversationSourceHistoryStructuralEquivalence(t *testing.T) {
	base := "agy:11111111-2222-4333-8444-555555555555:full:api-errors:content-v4:step-ids-v2:mcp-tools:branch:abc:cut:2"
	for _, tc := range []struct {
		name           string
		previous, next string
		equivalent     bool
	}{
		{"identical", "source-one", "source-one", true},
		{"opaque tokens differ", "source-one", "source-two", false},
		// Older JS nodes encode a same-index unsafe rewrite in :revision:<hash>; a changed
		// revision must stay structural for rolling upgrades (#34140 review).
		{"old node revision change", base + ":revision:aaaaaaaaaaaaaaaaaaaa", base + ":revision:bbbbbbbbbbbbbbbbbbbb", false},
		{"old node revision change with probe", base + ":revision:aaa", base + ":revision:bbb:native-errors:1,4", false},
		{"old node same revision native error probe", base + ":revision:aaa", base + ":revision:aaa:native-errors:1,4", true},
		{"old node same revision native read failure", base + ":revision:aaa", base + ":revision:aaa:native-read-failed", true},
		{"old node same revision auto refusal notice", base + ":revision:aaa", base + ":revision:aaa:auto-refusal:7", true},
		{"native error probe", base, base + ":native-errors:1,4", true},
		{"native read failure probe", base, base + ":native-read-failed", true},
		{"auto refusal notice", base, base + ":auto-refusal:7", true},
		// A wake receipt inserts a visible wake notice; its suffix is never transport-only.
		{"old node wake receipt", base + ":revision:aaa", base + ":revision:aaa:wake:feed", false},
		{"old node wake witness change", base + ":revision:aaa:wake:feed", base + ":revision:aaa:wake:beef", false},
		{"node wake suffix added", base, base + ":wake:feed", false},
		{"node wake witness change", base + ":wake:feed", base + ":wake:beef", false},
		{"node wake with transport probe", base + ":wake:feed", base + ":wake:feed:native-read-failed", true},
		{"branch rewrite", base, base[:len(base)-len(":cut:2")] + ":branch:def", false},
		{"rewrite generation", base + ":rewrite:aaaa", base + ":rewrite:bbbb", false},
		{"same rewrite with probe", base + ":rewrite:aaaa", base + ":rewrite:aaaa:native-read-failed", true},
		{"rewind cut", base, base + "-1", false},
		{"truncation cut change", base, "agy:11111111-2222-4333-8444-555555555555:full:api-errors:content-v4:step-ids-v2:mcp-tools:branch:abc:cut:1", false},
		{"compact toggle", base, base + ":compact", false},
		{"projected epoch rotation", base, base + ":projected:1234abcd", false},
		{"schema change", base, "agy:11111111-2222-4333-8444-555555555555:full:api-errors:content-v5:step-ids-v2:mcp-tools:branch:abc:cut:2", false},
	} {
		if got := EquivalentSourceHistory(tc.previous, tc.next); got != tc.equivalent {
			t.Errorf("%s: EquivalentSourceHistory(%q, %q) = %v, want %v", tc.name, tc.previous, tc.next, got, tc.equivalent)
		}
	}
}

func TestConversationSourceObservationNarrowsInvalidation(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	if err := d.AdoptConversation(ctx, "root-machine", "root-chat", "first", "claude", "source-one"); err != nil {
		t.Fatal(err)
	}
	base := "agy:raw:full:api-errors:content-v4:step-ids-v2:branch:abc"
	activeHistory := base + ":revision:abc:cut:2"
	op := ConversationSwitch{OperationID: "narrow-source", ExpectedEpoch: 1, SourceSegment: "first", Request: json.RawMessage(`{}`)}
	if err := d.BeginConversationSwitch(ctx, "root-machine", "root-chat", op); err != nil {
		t.Fatal(err)
	}
	target := switchTestTarget("second", "target-chat", activeHistory)
	if err := d.PrepareConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, target, SegmentRoute{}, 100); err != nil {
		t.Fatal(err)
	}
	if err := d.ActivateConversationSegment(ctx, "root-machine", "root-chat", op.OperationID, 1); err != nil {
		t.Fatal(err)
	}
	before, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}
	if before.History != "source-one" || before.ProjectionVersion != 0 || len(before.Segments) != 2 {
		t.Fatalf("unexpected baseline conversation: %+v", before)
	}
	frozenEnd := *before.Segments[0].FrozenEnd
	frozenHistory := before.Segments[0].SourceHistory

	// A transport-only suffix change on the active segment updates its literal source
	// token and tail revision without rotating the logical history or the frozen segment.
	equivalent := base + ":revision:abc:cut:2:native-errors:1"
	if err := d.ObserveConversationSource(ctx, "target-machine", "target-chat", equivalent); err != nil {
		t.Fatal(err)
	}
	afterEquivalent, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}
	active, ok := afterEquivalent.Active()
	if !ok || active.ID != "second" {
		t.Fatalf("active segment changed: %+v", afterEquivalent.Segments)
	}
	if afterEquivalent.History != before.History || afterEquivalent.ProjectionVersion != before.ProjectionVersion {
		t.Fatalf("equivalent source update invalidated logical history: before=%+v after=%+v", before, afterEquivalent)
	}
	if afterEquivalent.Revision != before.Revision+1 {
		t.Fatalf("equivalent tail update revision = %d, want %d", afterEquivalent.Revision, before.Revision+1)
	}
	if active.SourceHistory != equivalent {
		t.Fatalf("active source history = %q, want %q", active.SourceHistory, equivalent)
	}
	retired := afterEquivalent.Segments[0]
	if retired.SourceHistory != frozenHistory || retired.FrozenEnd == nil || *retired.FrozenEnd != frozenEnd {
		t.Fatalf("retired frozen segment was rewritten: %+v", retired)
	}

	// A second equivalent update (native-read-failed / auto-refusal probes) also stays stable.
	equivalent2 := base + ":revision:abc:cut:2:native-read-failed:auto-refusal:2"
	if err := d.ObserveConversationSource(ctx, "target-machine", "target-chat", equivalent2); err != nil {
		t.Fatal(err)
	}
	afterSecond, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}
	if afterSecond.History != before.History || afterSecond.ProjectionVersion != before.ProjectionVersion {
		t.Fatalf("second equivalent update rotated history: %+v", afterSecond)
	}
	if active2, _ := afterSecond.Active(); active2.SourceHistory != equivalent2 {
		t.Fatalf("active source history after second equivalent update = %q", active2.SourceHistory)
	}

	// Equivalent transport suffix updates reported for a retired frozen segment are ignored:
	// its pinned generation and the conversation history remain unchanged.
	if err := d.ObserveConversationSource(ctx, "root-machine", "root-chat", frozenHistory+":native-read-failed"); err != nil {
		t.Fatal(err)
	}
	afterFrozenEquivalent, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}
	if afterFrozenEquivalent.History != before.History || afterFrozenEquivalent.ProjectionVersion != before.ProjectionVersion {
		t.Fatalf("retired frozen equivalent update invalidated conversation: %+v", afterFrozenEquivalent)
	}
	if afterFrozenEquivalent.Segments[0].SourceHistory != frozenHistory {
		t.Fatalf("retired frozen source history rewritten to %q", afterFrozenEquivalent.Segments[0].SourceHistory)
	}

	// A real rewind (cut change) rotates the logical conversation history and projection version,
	// while earlier retired frozen segments remain untouched.
	rewound := base + ":revision:abc:cut:1"
	if err := d.ObserveConversationSource(ctx, "target-machine", "target-chat", rewound); err != nil {
		t.Fatal(err)
	}
	afterRewind, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}
	if afterRewind.History == before.History {
		t.Fatalf("real rewind did not rotate logical history: %+v", afterRewind)
	}
	if afterRewind.ProjectionVersion != before.ProjectionVersion+1 {
		t.Fatalf("projection version after rewind = %d, want %d", afterRewind.ProjectionVersion, before.ProjectionVersion+1)
	}
	if afterRewind.Segments[0].SourceHistory != frozenHistory || *afterRewind.Segments[0].FrozenEnd != frozenEnd {
		t.Fatalf("rewind mutated retired frozen segment: %+v", afterRewind.Segments[0])
	}
	if activeRewound, _ := afterRewind.Active(); activeRewound.SourceHistory != rewound {
		t.Fatalf("active source history after rewind = %q, want %q", activeRewound.SourceHistory, rewound)
	}

	// A branch switch is also structural and must rotate again.
	branchRewrite := "agy:raw:full:api-errors:content-v4:step-ids-v2:branch:def:cut:1"
	if err := d.ObserveConversationSource(ctx, "target-machine", "target-chat", branchRewrite); err != nil {
		t.Fatal(err)
	}
	afterBranch, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}
	if afterBranch.History == afterRewind.History || afterBranch.ProjectionVersion != afterRewind.ProjectionVersion+1 {
		t.Fatalf("branch rewrite did not rotate history: %+v", afterBranch)
	}
}

func TestConversationSourceObservationRotatesOnOldRevisionAndWake(t *testing.T) {
	d, _ := historyDB(t)
	ctx := t.Context()
	base := "agy:raw:full:api-errors:content-v4:step-ids-v2:branch:abc:cut:2"
	if err := d.AdoptConversation(ctx, "root-machine", "root-chat", "first", "antigravity", base+":revision:aaa"); err != nil {
		t.Fatal(err)
	}
	before, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}

	// Transport-only probes on the same old-node revision stay equivalent.
	if err := d.ObserveConversationSource(ctx, "root-machine", "root-chat", base+":revision:aaa:native-errors:1:native-read-failed"); err != nil {
		t.Fatal(err)
	}
	afterProbe, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}
	if afterProbe.History != before.History || afterProbe.ProjectionVersion != before.ProjectionVersion {
		t.Fatalf("transport-only probe rotated history: %+v", afterProbe)
	}

	// Older JS nodes encode a same-index unsafe rewrite in :revision:<hash>; the changed hash must
	// rotate projection version and logical history so durable items never stay stale.
	if err := d.ObserveConversationSource(ctx, "root-machine", "root-chat", base+":revision:bbb"); err != nil {
		t.Fatal(err)
	}
	afterRevision, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}
	if afterRevision.History == afterProbe.History || afterRevision.ProjectionVersion != afterProbe.ProjectionVersion+1 {
		t.Fatalf("old-node revision change did not rotate history: %+v", afterRevision)
	}

	// A wake receipt inserts a visible wake notice; its suffix change must rotate too.
	if err := d.ObserveConversationSource(ctx, "root-machine", "root-chat", base+":revision:bbb:wake:feed"); err != nil {
		t.Fatal(err)
	}
	afterWake, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}
	if afterWake.History == afterRevision.History || afterWake.ProjectionVersion != afterRevision.ProjectionVersion+1 {
		t.Fatalf("wake suffix change did not rotate history: %+v", afterWake)
	}

	// A transport probe beside the same wake stays stable; a changed wake witness rotates again.
	if err := d.ObserveConversationSource(ctx, "root-machine", "root-chat", base+":revision:bbb:wake:feed:native-read-failed"); err != nil {
		t.Fatal(err)
	}
	afterWakeProbe, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}
	if afterWakeProbe.History != afterWake.History || afterWakeProbe.ProjectionVersion != afterWake.ProjectionVersion {
		t.Fatalf("transport probe beside wake rotated history: %+v", afterWakeProbe)
	}
	if err := d.ObserveConversationSource(ctx, "root-machine", "root-chat", base+":revision:bbb:wake:beef"); err != nil {
		t.Fatal(err)
	}
	afterWakeChange, err := d.LogicalConversation(ctx, "root-machine", "root-chat")
	if err != nil {
		t.Fatal(err)
	}
	if afterWakeChange.History == afterWakeProbe.History || afterWakeChange.ProjectionVersion != afterWakeProbe.ProjectionVersion+1 {
		t.Fatalf("wake witness change did not rotate history: %+v", afterWakeChange)
	}
}
