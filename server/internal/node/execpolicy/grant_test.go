package execpolicy

import (
	"bytes"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestGrantBindsActualTargetAndIsSingleUse(t *testing.T) {
	var store PolicyStore
	var grants GrantStore
	now := time.Now()
	snap, _, _ := store.Publish(Snapshot{}, proto.AssistantLark{}, now)
	target := NewTarget("send", "s", "post", "/messages", "a=1&a=2&b=3", "account")
	body := []byte(`{"text":"original"}`)
	edited := []byte(`{"text":"edited"}`)
	match := func(b []byte) bool { return bytes.Equal(body, b) }
	card := proto.LarkLetThrough{Kind: proto.LarkThroughCard, InteractionID: "card"}
	if !grants.Issue(snap, target, match, edited, card, now) {
		t.Fatal("verified policy refused")
	}
	edited[0] = '!'
	for _, change := range []func(*Target){
		func(t *Target) { t.command = "edit" },
		func(t *Target) { t.session = "" },
		func(t *Target) { t.session = "other" },
		func(t *Target) { t.method = "DELETE" },
		func(t *Target) { t.path += "/other" },
		func(t *Target) { t.query = queryKey("a=2&a=1&b=3") },
		func(t *Target) { t.query = queryKey("a=1&a=2&b=3&c=%") },
		func(t *Target) { t.account = "other" },
	} {
		actual := target
		change(&actual)
		if _, _, _, ok := grants.Consume(&store, snap, actual, true, body, now); ok {
			t.Fatalf("matched different target %+v", actual)
		}
	}
	for _, b := range [][]byte{nil, []byte("{}")} {
		if _, _, _, ok := grants.Consume(&store, snap, target, true, b, now); ok {
			t.Fatal("matched unconfirmed body")
		}
	}
	refreshed, _, _ := store.Publish(snap, snap.Config(), now.Add(time.Second))
	actual := NewTarget("send", "s", "POST", "/messages", "b=3&a=1&a=2", "account")
	var spent atomic.Int32
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			session, proof, rewrite, ok := grants.Consume(&store, refreshed, actual, true, body, now.Add(time.Second))
			if !ok {
				return
			}
			spent.Add(1)
			if session != "s" || proof.InteractionID != "card" || string(rewrite) != `{"text":"edited"}` {
				t.Error("wrong approval or rewrite")
			}
		})
	}
	wg.Wait()
	if spent.Load() != 1 {
		t.Fatalf("spent grant %d times", spent.Load())
	}
}

func TestGrantCannotSurvivePolicyChangeOrExpiry(t *testing.T) {
	var store, other PolicyStore
	var grants GrantStore
	now := time.Now()
	target := NewTarget("send", "s", "POST", "/messages", "", "")
	issue := func(p Snapshot) bool { return grants.Issue(p, target, nil, nil, proto.LarkLetThrough{}, now) }
	if issue(store.Snapshot()) {
		t.Fatal("unknown policy issued grant")
	}
	approved, _, _ := store.Publish(Snapshot{}, proto.AssistantLark{}, now)
	issue(approved)
	reject := func(s *PolicyStore, checked Snapshot, at time.Time) {
		t.Helper()
		if _, _, _, ok := grants.Consume(s, checked, target, true, nil, at); ok {
			t.Fatal("spent stale grant")
		}
	}
	replacement, _, _ := other.Publish(Snapshot{}, approved.Config(), now)
	reject(&other, approved, now)
	reject(&other, replacement, now)
	changed, _, _ := store.Publish(approved, proto.AssistantLark{Gates: []proto.CommandGate{{Command: "changed"}}}, now)
	reject(&store, approved, now)
	reject(&store, changed, now)
	restored, _, _ := store.Publish(changed, approved.Config(), now)
	reject(&store, restored, now)
	issue(restored)
	store.Invalidate()
	reject(&store, restored, now)
	if issue(store.Snapshot()) {
		t.Fatal("invalidated policy issued grant")
	}
	fresh, _, _ := store.Publish(store.Snapshot(), approved.Config(), now)
	reject(&store, fresh, now)
	issue(fresh)
	reject(&store, fresh, now.Add(GrantLifetime))
	if len(grants.Pending()) != 0 {
		t.Fatal("expired grants retained")
	}
}
