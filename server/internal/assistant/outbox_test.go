//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func push(id string) NotifyRequest {
	return NotifyRequest{Notification: Notification{ID: id, Kind: NotifyPush, Title: id}}
}

func TestSourceSyncOutboxDropsRecoveredNotice(t *testing.T) {
	h := newOutboxHub(t)
	out := &memOutbox{}
	ctx := t.Context()
	now := time.Now().UTC()
	active := connectorwire.SyncIncident{Source: "mail", Category: connectorwire.SyncCategoryMail,
		Health: connectorwire.SyncHealth{Subject: "active", Stage: connectorwire.SyncInboxAccount, State: connectorwire.SyncPartial,
			Sustained: true, FailureSince: now.Add(-2 * time.Hour), LastP1At: now}}
	prior := active
	prior.Health.Subject = "recovered"
	activeID := (connectorwire.SyncNotice{Incident: active, Level: connectorwire.SyncNoticeImportant, At: now}).ID()
	staleID := (connectorwire.SyncNotice{Incident: prior, Level: connectorwire.SyncNoticeImportant, At: now}).ID()
	for _, id := range []string{staleID, activeID, "ordinary-push"} {
		body, err := json.Marshal(push(id).Notification)
		if err != nil {
			t.Fatal(err)
		}
		if err := out.OutboxAdd(ctx, db.OutboxItem{Kind: outboxPush, ID: id, Body: body, CreatedAt: now}, pushesKept, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	// Start a new Manager against an outbox written by the previous process.
	options := BusOptions{Hub: h.srv.URL, Token: "jb_x", Logf: testLogf(t), Backoff: 20 * time.Millisecond, Outbox: out}
	b := NewBusHub(options)
	svc := New(Options{Hub: b, Store: func() Store { return &memStore{} }, Logf: testLogf(t)})
	svc.SetExtensions(&sourceSyncFixture{health: []connectorwire.SyncIncident{active}})
	run, cancel := context.WithCancel(ctx)
	served := make(chan error, 1)
	go func() { served <- b.Serve(run, svc) }()
	t.Cleanup(func() { cancel(); <-served })
	h.up.Store(true)
	wait, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	if err := b.client.Wait(wait); err != nil {
		t.Fatal(err)
	}
	if err := b.handOver(wait); err != nil {
		t.Fatal(err)
	}
	if got := h.taken(); !slices.Contains(got, "push ordinary-push") || !slices.Contains(got, "push "+activeID) || slices.Contains(got, "push "+staleID) {
		t.Fatalf("replayed %q, want the active source and ordinary pushes only", got)
	}
}

func live(kind string) Broadcast {
	raw, _ := json.Marshal(map[string]string{"type": kind})
	return Broadcast{Message: raw}
}

// Queued messages reach the reconnected hub in order before live delivery resumes.
func TestTheOutboxKeepsWhatTheHubMissed(t *testing.T) {
	h := newOutboxHub(t)
	h.take("broadcast directions") // The manager syncs its direction tree in the background.
	out := &memOutbox{}
	b := startOutboxManager(t, h, out)
	ctx := context.Background()
	if res, err := b.NotifyRequest(ctx, push("ntf_1")); err != nil || !res.Queued || res.Devices != nil {
		t.Fatalf("a push while the hub is away: %+v %v (want it kept, answered Queued)", res, err)
	}
	b.Broadcast(ctx, live("todos"))
	if _, err := b.NotifyRequest(ctx, push("ntf_2")); err != nil {
		t.Fatal(err)
	}
	if out.len() != 3 {
		t.Fatalf("kept %d", out.len())
	}
	h.up.Store(true)
	h.waitFor(t, []string{"push ntf_1", "broadcast todos", "push ntf_2"})
	waitForCondition(t, 5*time.Second, "the hub to drain the outbox", func() bool { return out.len() == 0 })
	if _, err := b.NotifyRequest(ctx, push("ntf_3")); err != nil {
		t.Fatal(err)
	}
	h.waitFor(t, []string{"push ntf_1", "broadcast todos", "push ntf_2", "push ntf_3"})
	// Away again: kept again, and handed over when it is back.
	h.drop()
	waitForCondition(t, 5*time.Second, "the manager to disconnect", func() bool { return !b.Connected() })
	if _, err := b.NotifyRequest(ctx, push("ntf_4")); err != nil {
		t.Fatal(err)
	}
	h.up.Store(true)
	h.waitFor(t, []string{"push ntf_1", "broadcast todos", "push ntf_2", "push ntf_3", "push ntf_4"})
}

func TestNotifyRequestReturnsHubResult(t *testing.T) {
	h := newOutboxHub(t)
	h.notifyReply = json.RawMessage(`{"devices":0,"kept":1,"ok":true,"reason":"no_device"}`)
	h.up.Store(true)
	out := &memOutbox{}
	b := startOutboxManager(t, h, out)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := b.client.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	res, err := b.NotifyRequest(ctx, push("ntf_live"))
	if err != nil || !res.OK || res.Devices == nil || *res.Devices != 0 || res.Kept != 1 || res.Reason != "no_device" || res.Queued {
		t.Fatalf("live notify.request = %+v, %v, want the hub's delivery counts", res, err)
	}
	h.waitFor(t, []string{"push ntf_live"})
	if out.len() != 0 {
		t.Fatalf("outbox kept %d items after a live reply", out.len())
	}
}

func TestTheOutboxToAnOlderHub(t *testing.T) {
	h := newOutboxHub(t)
	h.legacy = true
	out := &memOutbox{}
	b := startOutboxManager(t, h, out)
	waitForCondition(t, 5*time.Second, "the manager to start", func() bool { return b.service() != nil })
	s := b.service()
	s.notifs.mu.Lock()
	s.notifs.items = []assistantwire.NotificationRecord{{ID: "ntf_1", Title: "Queued notice", Held: true, HeldReason: "quiet"}}
	s.notifs.mu.Unlock()
	ix := proto.Interaction{ID: "ix_question", CreatedAt: time.Now(), ContextView: []byte(`{"fallback":"One region"}`)}
	s.fleet.mu.Lock()
	s.ixMapLocked()[ix.ID] = &pending{ix: ix}
	s.fleet.mu.Unlock()
	request := NotifyRequest{Notification: Notification{ID: "ntf_1", Kind: assistantwire.NotifyInput,
		Interaction: &ix}}
	if res, err := b.NotifyRequest(t.Context(), request); err != nil || !res.Queued {
		t.Fatalf("notify.request offline = %+v, %v, want queued", res, err)
	}
	closed := ix
	closed.CreatedAt = ix.CreatedAt.Add(-time.Minute)
	request.Notification.ID, request.Notification.Interaction = "ntf_closed", &closed
	if res, err := b.NotifyRequest(t.Context(), request); err != nil || !res.Queued {
		t.Fatalf("earlier occurrence offline = %+v, %v, want queued", res, err)
	}
	b.Broadcast(t.Context(), live("assistant_feed"))
	h.up.Store(true)
	h.waitFor(t, []string{"reply ntf_1", "broadcast assistant_feed"})
	waitForCondition(t, 5*time.Second, "the legacy hub to drain the outbox", func() bool { return out.len() == 0 })
	s.notifs.mu.Lock()
	defer s.notifs.mu.Unlock()
	if len(s.notifs.items) != 1 || !s.notifs.items[0].Held || s.notifs.items[0].HeldReason != "quiet" {
		t.Fatalf("bare acknowledgment changed the ledger: %+v", s.notifs.items)
	}
}

func TestTheOutboxDropsStaleItemsAndRetries(t *testing.T) {
	retry := outboxRetry
	outboxRetry = 50 * time.Millisecond
	t.Cleanup(func() { outboxRetry = retry })
	h := newOutboxHub(t)
	h.failN.Store(1)
	out := &memOutbox{}
	old, _ := json.Marshal(map[string]string{"type": "todos"})
	_ = out.OutboxAdd(context.Background(), db.OutboxItem{ID: "bc_old", Kind: outboxBroadcast, Body: old,
		CreatedAt: time.Now().Add(-2 * broadcastKeep)}, broadcastsKept, time.Time{})
	n, _ := json.Marshal(push("ntf_old").Notification)
	_ = out.OutboxAdd(context.Background(), db.OutboxItem{ID: "ntf_old", Kind: outboxPush, Body: n,
		CreatedAt: time.Now().Add(-2 * pushKeep)}, pushesKept, time.Time{})
	nf, _ := json.Marshal(push("ntf_1").Notification)
	_ = out.OutboxAdd(context.Background(), db.OutboxItem{ID: "ntf_1", Kind: outboxPush, Body: nf}, pushesKept, time.Time{})
	startOutboxManager(t, h, out) // a manager started again with what an earlier run kept
	h.up.Store(true)
	h.waitFor(t, []string{"push ntf_1", "push ntf_1"}) // sent again after the lost answer (the real hub delivers it once)
	waitForCondition(t, 5*time.Second, "the acknowledged push to leave the outbox", func() bool { return out.len() == 0 })
}

// slowReport is extensions whose report on a new connection takes until release: the outbox waits for it.
type slowReport struct {
	Extensions
	release chan struct{}
}

func (s slowReport) Hello(json.RawMessage) {}
func (s slowReport) BusUp()                { <-s.release }
func (s slowReport) Event(string, json.RawMessage) bool {
	return false
}
func (s slowReport) AppCall(context.Context, assistantwire.AppCall) (json.RawMessage, bool, error) {
	return nil, false, nil
}

// The outbox goes after the manager reported its state on the new connection (its cards, its extensions): a card's
// push the hub got before the card would be refused.
func TestTheOutboxWaitsForTheReport(t *testing.T) {
	h := newOutboxHub(t)
	rep := slowReport{release: make(chan struct{})}
	b := startOutboxManager(t, h, &memOutbox{}, rep)
	if _, err := b.NotifyRequest(context.Background(), push("ntf_1")); err != nil {
		t.Fatal(err)
	}
	h.up.Store(true)
	deadline := time.Now().Add(5 * time.Second)
	for !b.Connected() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if got := h.taken(); len(got) != 0 {
		t.Fatalf("handed over before the report: %q", got)
	}
	close(rep.release)
	h.waitFor(t, []string{"push ntf_1"})
}

// A push whose call did not get an answer (a hub that stopped answering) is kept, not lost.
func TestAPushThatTimedOutIsKept(t *testing.T) {
	h := newOutboxHub(t)
	out := &memOutbox{}
	b := startOutboxManager(t, h, out)
	h.up.Store(true)
	deadline := time.Now().Add(5 * time.Second)
	for !b.Connected() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	h.mu.Lock()
	h.freeze = true
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := b.NotifyRequest(ctx, push("ntf_slow")); err != nil {
		t.Fatalf("a push the hub did not answer: %v", err)
	}
	if out.len() != 1 {
		t.Fatalf("kept %d", out.len())
	}
}

// What the outbox keeps: not a coded answer of the hub about the item (it would get the same), but a connection the
// hub no longer takes calls on, a timeout or a dropped bus; and never a body that is not JSON.
func TestWhatTheOutboxKeeps(t *testing.T) {
	if !answered(&rpc.Error{Code: "no_device", Message: "x"}) {
		t.Error("a coded refusal kept")
	}
	if answered(&rpc.Error{Code: bus.CodeStaleConnection, Message: "x"}) {
		t.Error("a stale connection's refusal taken for the hub's answer")
	}
	if answered(context.DeadlineExceeded) || answered(bus.ErrOffline) || answered(rpc.ErrClosed) {
		t.Error("an unanswered send taken for an answer")
	}
	b := NewBusHub(BusOptions{Hub: "http://127.0.0.1:1", Token: "jb_x", Logf: testLogf(t), Outbox: &memOutbox{}})
	if b.keep(context.Background(), "bc_bad", outboxBroadcast, []byte(`{"type":`)) {
		t.Error("a body that is not JSON kept")
	}
	if !b.keep(context.Background(), "bc_ok", outboxBroadcast, []byte(`{"type":"todos"}`)) {
		t.Error("a JSON body not kept")
	}
}

func TestSourceSyncReadFailureDoesNotHoldOrdinaryPushes(t *testing.T) {
	h := newOutboxHub(t)
	out := &memOutbox{}
	ctx := t.Context()
	now := time.Now()
	rows := []struct {
		id string
		at time.Time
	}{
		{"source_sync_old", now.Add(-25 * time.Hour)}, {"source_sync_wait", now},
	}
	for i := 1; i < outboxBatch; i++ {
		rows = append(rows, struct {
			id string
			at time.Time
		}{fmt.Sprintf("source_sync_wait_%d", i), now})
	}
	rows = append(rows, struct {
		id string
		at time.Time
	}{"ordinary-push", now})
	for _, row := range rows {
		body, err := json.Marshal(push(row.id).Notification)
		if err != nil {
			t.Fatal(err)
		}
		if err := out.OutboxAdd(ctx, db.OutboxItem{Kind: outboxPush, ID: row.id, Body: body, CreatedAt: row.at}, pushesKept, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	b := NewBusHub(BusOptions{Hub: h.srv.URL, Token: "jb_x", Logf: testLogf(t), Outbox: out})
	svc := New(Options{Hub: b, Store: func() Store { return &memStore{} }, Logf: testLogf(t)})
	svc.SetExtensions(&sourceSyncFixture{err: errors.New("source read unavailable")})
	run, cancel := context.WithCancel(ctx)
	served := make(chan error, 1)
	go func() { served <- b.Serve(run, svc) }()
	t.Cleanup(func() { cancel(); <-served })
	h.up.Store(true)
	wait, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	if err := b.client.Wait(wait); err != nil {
		t.Fatal(err)
	}
	_ = b.handOver(wait)
	if got := h.taken(); !slices.Contains(got, "push ordinary-push") || slices.Contains(got, "push source_sync_wait") || slices.Contains(got, "push source_sync_old") {
		t.Fatalf("delivered %v", got)
	}
	pending, err := out.OutboxItems(ctx, 10)
	if err != nil || !slices.ContainsFunc(pending, func(it db.OutboxItem) bool { return it.ID == "source_sync_wait" }) || slices.ContainsFunc(pending, func(it db.OutboxItem) bool { return it.ID == "source_sync_old" }) {
		t.Fatalf("pending %v, %v", pending, err)
	}
}
