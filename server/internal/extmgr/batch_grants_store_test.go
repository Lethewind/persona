package extmgr

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

type batchPolicyExt struct {
	runs int
}

func (*batchPolicyExt) ID() string   { return "noteext" }
func (*batchPolicyExt) Name() string { return "NoteExt" }
func (*batchPolicyExt) Manifest() connector.Manifest {
	return connector.Manifest{
		Capabilities: []connector.Capability{connector.CapStatus, connector.CapActions},
		WritePolicies: []connector.WritePolicy{
			{Action: "noteext_note_add", Reversible: true, ResourceArg: "list"},
			{Action: "noteext_message_send", Reversible: true, ResourceArg: "chat"},
		},
		Proxy: true,
	}
}
func (*batchPolicyExt) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}
func (*batchPolicyExt) Actions() []proto.Tool {
	return []proto.Tool{
		{Name: "noteext_note_add"},
		{Name: "noteext_message_send"},
	}
}
func (*batchPolicyExt) Describe(_ context.Context, name string, _ json.RawMessage) (connector.Action, string, error) {
	return connector.Action{Name: name}, "Write " + name, nil
}
func (c *batchPolicyExt) Do(_ context.Context, _ string, _ json.RawMessage) (string, error) {
	c.runs++
	return "ok", nil
}

func TestBatchGrantsStoreSurvivesRestartAndHandlesCorruption(t *testing.T) {
	ctx := context.Background()
	store := newKeepStore()

	// Manager 1 grants a batch on one card.
	h1 := newTestManager(t)
	h1.store = store
	h1.startConnectorGate(ctx)
	c1 := &batchPolicyExt{}
	if err := h1.addConnector(c1); err != nil {
		t.Fatal(err)
	}
	yes := true
	cards1 := 0
	hubOf(h1).answer = func(proto.Interaction) proto.Resolution {
		cards1++
		return proto.Resolution{Allow: &yes}
	}
	ownerCtx := connector.WithOwnerCaller(ctx)
	if res := h1.callConnector(ownerCtx, asker{machine: "box", session: "conv-batch"}, "noteext_note_add", json.RawMessage(`{"list":"inbox","text":"a"}`)); res.IsError {
		t.Fatalf("first batch write: %+v", res)
	}
	if cards1 != 1 || c1.runs != 1 {
		t.Fatalf("h1 cards=%d runs=%d, want 1, 1", cards1, c1.runs)
	}

	// Manager 2 restarts on the same store and reuses the persisted batch grant without a card.
	h2 := newTestManager(t)
	h2.store = store
	h2.startConnectorGate(ctx)
	c2 := &batchPolicyExt{}
	if err := h2.addConnector(c2); err != nil {
		t.Fatal(err)
	}
	cards2 := 0
	hubOf(h2).answer = func(proto.Interaction) proto.Resolution {
		cards2++
		return proto.Resolution{Allow: &yes}
	}
	if res := h2.callConnector(ownerCtx, asker{machine: "box", session: "conv-batch"}, "noteext_note_add", json.RawMessage(`{"list":"inbox","text":"b"}`)); res.IsError {
		t.Fatalf("post-restart batch write: %+v", res)
	}
	if cards2 != 0 || c2.runs != 1 {
		t.Fatalf("post-restart cards=%d runs=%d, want 0 cards and 1 run", cards2, c2.runs)
	}

	// Corrupt JSON elements are skipped per-item without dropping valid entries, and red-line actions are ignored.
	validGrant, _ := json.Marshal(connector.PersistedBatchGrant{
		Conversation: "conv-good",
		Connector:    "noteext",
		Action:       "noteext_note_add",
		Resource:     "good-list",
		Expires:      time.Now().Add(5 * time.Minute),
		Left:         5,
		Card:         "ix_good",
	})
	redlineGrant, _ := json.Marshal(connector.PersistedBatchGrant{
		Conversation: "conv-good",
		Connector:    "noteext",
		Action:       "noteext_message_send",
		Resource:     "chat1",
		Expires:      time.Now().Add(5 * time.Minute),
		Left:         5,
		Card:         "ix_bad",
	})
	expiredGrant, _ := json.Marshal(connector.PersistedBatchGrant{
		Conversation: "conv-good",
		Connector:    "noteext",
		Action:       "noteext_note_add",
		Resource:     "expired-list",
		Expires:      time.Now().Add(-time.Minute),
		Left:         5,
	})
	mixed := []json.RawMessage{
		json.RawMessage(`null`),
		json.RawMessage(`123`),
		json.RawMessage(`{"left":"not-an-int"}`),
		validGrant,
		redlineGrant,
		expiredGrant,
	}
	if err := store.PutSetting(ctx, batchGrantsKey, mixed); err != nil {
		t.Fatal(err)
	}

	h3 := newTestManager(t)
	h3.store = store
	h3.startConnectorGate(ctx)
	c3 := &batchPolicyExt{}
	if err := h3.addConnector(c3); err != nil {
		t.Fatal(err)
	}
	cards3 := 0
	hubOf(h3).answer = func(proto.Interaction) proto.Resolution {
		cards3++
		return proto.Resolution{Allow: &yes}
	}
	// Good entry survived corruption.
	if res := h3.callConnector(ownerCtx, asker{machine: "box", session: "conv-good"}, "noteext_note_add", json.RawMessage(`{"list":"good-list"}`)); res.IsError {
		t.Fatalf("good-list call: %+v", res)
	}
	if cards3 != 0 {
		t.Fatalf("good-list asked for a card despite valid persisted entry: cards=%d", cards3)
	}
	// Red-line and expired entries were rejected and must ask.
	if res := h3.callConnector(ownerCtx, asker{machine: "box", session: "conv-good"}, "noteext_message_send", json.RawMessage(`{"chat":"chat1"}`)); res.IsError {
		t.Fatalf("redline call: %+v", res)
	}
	if cards3 != 1 {
		t.Fatalf("red-line action bypassed card: cards=%d", cards3)
	}
	if res := h3.callConnector(ownerCtx, asker{machine: "box", session: "conv-good"}, "noteext_note_add", json.RawMessage(`{"list":"expired-list"}`)); res.IsError {
		t.Fatalf("expired call: %+v", res)
	}
	if cards3 != 2 {
		t.Fatalf("expired grant bypassed card: cards=%d", cards3)
	}
}

func TestBatchGrantsStoreGracefulWithoutDatabase(t *testing.T) {
	ctx := context.Background()
	h := newTestManager(t)
	// h.store is nil
	s := &settingBatchGrantStore{h: h}
	if loaded, err := s.Load(ctx); err != nil || len(loaded) != 0 {
		t.Fatalf("nil-db Load = (%v, %v), want (nil, nil)", loaded, err)
	}
	if err := s.Save(ctx, []connector.PersistedBatchGrant{{
		Conversation: "c", Connector: "noteext", Action: "noteext_note_add", Resource: "r",
		Expires: time.Now().Add(time.Minute), Left: 1,
	}}); err != nil {
		t.Fatalf("nil-db Save err = %v, want nil", err)
	}
}
