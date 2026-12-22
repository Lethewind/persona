package pushburst

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestStructuredPushKeyParts(t *testing.T) {
	cases := []struct {
		key      string
		kind, id string
		token    string
		wantOK   bool
	}{
		{assistantwire.TodoPushKey("todo_1", assistantwire.TodoPushDecide), "todo", "todo_1", assistantwire.TodoPushDecide, true},
		{" todo:todo_1:needs_user ", "todo", "todo_1", assistantwire.TodoPushNeedsUser, true},
		{"concern:c1:blocked", "concern", "c1", "blocked", true},
		{" concern:c1:ready ", "concern", "c1", "ready", true},
		{"todo:todo_1@2026-11-14T10:00:00Z", "", "", "", false},
		{"concern:", "", "", "", false},
		{"concern:c1", "", "", "", false},
		{"concern:c1:", "", "", "", false},
		{"concern::blocked", "", "", "", false},
		{"concern:c1@round", "", "", "", false},
		{"unstructured", "", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			kind, id, token, ok := StructuredPushKeyParts(tc.key)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (kind=%q id=%q token=%q)", ok, tc.wantOK, kind, id, token)
			}
			if ok && (kind != tc.kind || id != tc.id || token != tc.token) {
				t.Fatalf("parts = %q,%q,%q want %q,%q,%q", kind, id, token, tc.kind, tc.id, tc.token)
			}
		})
	}
}

func TestConcernOfResolvedCard(t *testing.T) {
	cases := map[string]string{
		"concern-ask:c1":                      "c1",
		" concern-ask:c2 ":                    "c2",
		"concern:c3:blocked":                  "c3",
		"concern:c4":                          "c4",
		assistantwire.TodoAskCardID("todo_1"): "",
		"ix_1":                                "",
		"":                                    "",
	}
	for card, want := range cases {
		if got := ConcernOfResolvedCard(card); got != want {
			t.Errorf("ConcernOfResolvedCard(%q) = %q, want %q", card, got, want)
		}
	}
}

func TestTodoPushBookRingsOnceAndWindowExpires(t *testing.T) {
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	b := &TodoPushBook{}
	key := assistantwire.TodoPushKey("todo_1", assistantwire.TodoPushDecide)
	r1, ok := b.Reserve(now, key)
	if !ok || r1.token == 0 {
		t.Fatalf("first reserve = %+v,%v", r1, ok)
	}
	if _, ok := b.Reserve(now.Add(time.Minute), key); ok {
		t.Fatal("duplicate within window was reserved")
	}
	b.Settle(r1, true)
	if _, ok := b.Reserve(now.Add(time.Hour), key); ok {
		t.Fatal("allowed settle must retain the lock for the window")
	}
	// A denied settle releases the token.
	b2 := &TodoPushBook{}
	r, ok := b2.Reserve(now, key)
	if !ok {
		t.Fatal("first reserve failed")
	}
	b2.Settle(r, false)
	if _, ok := b2.Reserve(now.Add(time.Minute), key); !ok {
		t.Fatal("denied settle must release the reservation")
	}
	// Window expiry prunes and allows again.
	b3 := &TodoPushBook{}
	r3, _ := b3.Reserve(now, key)
	b3.Settle(r3, true)
	if _, ok := b3.Reserve(now.Add(DefaultTodoPushWindow), key); !ok {
		t.Fatal("reservation at exactly the window must have expired")
	}
}

func TestTodoPushBookStaleTokenDoesNotReleaseNewClaim(t *testing.T) {
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	b := &TodoPushBook{}
	key := "concern:c1:blocked"
	old, _ := b.Reserve(now, key)
	b.Settle(old, false) // release old token
	newRes, ok := b.Reserve(now.Add(time.Minute), key)
	if !ok {
		t.Fatal("new reserve failed after release")
	}
	// The stale token must not release the new claim.
	b.Settle(old, false)
	if _, ok := b.Reserve(now.Add(2*time.Minute), key); ok {
		t.Fatal("stale token released the current reservation")
	}
	// Settling the current token denies and releases.
	b.Settle(newRes, false)
	if _, ok := b.Reserve(now.Add(3*time.Minute), key); !ok {
		t.Fatal("current token settle did not release")
	}
}

func TestTodoPushBookConcernStateChangeReleasesPriorState(t *testing.T) {
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	b := &TodoPushBook{}
	blocked := "concern:c1:blocked"
	ready := "concern:c1:ready"
	rBlocked, _ := b.Reserve(now, blocked)
	b.Settle(rBlocked, true)
	// New state rings and, when allowed, clears the earlier state.
	rReady, ok := b.Reserve(now.Add(time.Minute), ready)
	if !ok {
		t.Fatal("new concern state must reserve")
	}
	b.Settle(rReady, true)
	if _, ok := b.Reserve(now.Add(2*time.Minute), blocked); !ok {
		t.Fatal("prior state must be released after the new state rang")
	}
	// A held new state neither locks itself nor evicts the prior rung state.
	b2 := &TodoPushBook{}
	rB, _ := b2.Reserve(now, blocked)
	b2.Settle(rB, true)
	rHeld, ok := b2.Reserve(now.Add(time.Minute), ready)
	if !ok {
		t.Fatal("held-state reserve should succeed")
	}
	b2.Settle(rHeld, false)
	if _, ok := b2.Reserve(now.Add(2*time.Minute), blocked); ok {
		t.Fatal("prior rung state must still be deduplicated")
	}
	if _, ok := b2.Reserve(now.Add(3*time.Minute), ready); !ok {
		t.Fatal("held new state must not lock the new state")
	}
}

func TestTodoPushBookResolveTodoAndCard(t *testing.T) {
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	b := &TodoPushBook{}
	key := assistantwire.TodoPushKey("todo_1", assistantwire.TodoPushDecide)
	r, ok := b.ReserveCard(now, key, assistantwire.TodoAskCardID("todo_1"))
	if !ok {
		t.Fatal("reserve failed")
	}
	b.Settle(r, true)
	b.ResolveTodo("todo_1")
	if _, ok := b.Reserve(now.Add(time.Minute), key); !ok {
		t.Fatal("ResolveTodo must release the structured key")
	}

	// Card resolution releases the mapped key.
	b2 := &TodoPushBook{}
	card := "ix_card_1"
	r2, _ := b2.ReserveCard(now, "concern:c9:waiting", card)
	b2.Settle(r2, true)
	b2.ResolveCard(card)
	if _, ok := b2.Reserve(now.Add(time.Minute), "concern:c9:waiting"); !ok {
		t.Fatal("ResolveCard must release the mapped concern key")
	}
	// A plain unmapped card is a no-op.
	b2.ResolveCard("ix_missing")
}

func TestTodoPushBookDeniedSecondCardPreservesPriorCardLink(t *testing.T) {
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)

	// Denied concern state transition on the same card must keep the prior rung state linked to that card.
	b := &TodoPushBook{}
	r1, ok := b.ReserveCard(now, "concern:c1:blocked", "card-1")
	if !ok {
		t.Fatal("first concern reserve failed")
	}
	b.Settle(r1, true)
	r2, ok := b.ReserveCard(now.Add(time.Minute), "concern:c1:ready", "card-1")
	if !ok {
		t.Fatal("second concern state reserve failed")
	}
	b.Settle(r2, false)
	b.ResolveCard("card-1")
	if _, ok := b.Reserve(now.Add(2*time.Minute), "concern:c1:blocked"); !ok {
		t.Fatal("ResolveCard must still release prior active concern key after a denied second reservation on the same card")
	}

	// Denied second reason on the same to-do card must keep the first active reason linked to that card.
	b2 := &TodoPushBook{}
	decideKey := assistantwire.TodoPushKey("todo_1", assistantwire.TodoPushDecide)
	needsKey := assistantwire.TodoPushKey("todo_1", assistantwire.TodoPushNeedsUser)
	card := assistantwire.TodoAskCardID("todo_1")
	rA, ok := b2.ReserveCard(now, decideKey, card)
	if !ok {
		t.Fatal("first todo reserve failed")
	}
	b2.Settle(rA, true)
	rB, ok := b2.ReserveCard(now.Add(time.Minute), needsKey, card)
	if !ok {
		t.Fatal("second todo reserve failed")
	}
	b2.Settle(rB, false)
	b2.ResolveCard(card)
	if _, ok := b2.Reserve(now.Add(2*time.Minute), decideKey); !ok {
		t.Fatal("ResolveCard must still release first active todo key after a denied second reservation on the same card")
	}
}

func TestTodoPushBookUnstructuredKeysPassThrough(t *testing.T) {
	b := &TodoPushBook{}
	for _, key := range []string{"plain", "todo:todo_1@round", ""} {
		r, ok := b.Reserve(time.Now(), key)
		if !ok || r.token != 0 {
			t.Fatalf("key %q: reservation = %+v ok=%v, want zero/true", key, r, ok)
		}
	}
}

func TestTodoPushBookConcurrentRace(t *testing.T) {
	b := &TodoPushBook{}
	now := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)
	key := "concern:race:blocked"
	var wg sync.WaitGroup
	var allowed int64
	var mu sync.Mutex
	for range 32 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r, ok := b.Reserve(now.Add(time.Duration(i)*time.Millisecond), key)
			if ok {
				mu.Lock()
				allowed++
				mu.Unlock()
				b.Settle(r, true)
			}
		}(0)
	}
	wg.Wait()
	if allowed != 1 {
		t.Fatalf("concurrent reserves allowed %d, want exactly 1", allowed)
	}
	// Exercise settle/resolve paths under contention too.
	for range 32 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			k := fmt.Sprintf("todo:t%d:reason", i%8)
			r, ok := b.Reserve(now, k)
			if ok {
				b.Settle(r, i%2 == 0)
			}
			b.ResolveTodo(fmt.Sprintf("t%d", i%8))
		}(0)
	}
	wg.Wait()
}
