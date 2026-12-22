package searchindex

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestForgetRefusalsLeavesTransientRetries(t *testing.T) {
	c := &Component{}
	c.search.init()
	now := time.Now()
	permanent := searchKey{machine: "server", session: "retired"}
	transient := searchKey{machine: "server", session: "offline"}
	c.search.refusal[permanent] = searchRefusal{Version: 1, Key: "retired"}
	c.search.retry[transient] = now.Add(time.Minute)

	c.ForgetRefusals()

	if _, ok := c.search.refusal[permanent]; ok {
		t.Fatal("structural invalidation left the refusal state")
	}
	if _, ok := c.search.retry[transient]; !ok {
		t.Fatal("structural invalidation cleared an unrelated transient retry")
	}
}

// A machine another manager owns stays refused however its conversations change and through logical changes: only a
// machine that is this manager's now ends its wait.
func TestOwnershipRefusalWaitsForTheMachineToBeOurs(t *testing.T) {
	c := &Component{}
	c.search.init()
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	moved := searchKey{machine: "laptop", session: "chat"}
	still := searchKey{machine: "desk", session: "chat"}
	retired := searchKey{machine: "server", session: "retired"}
	offline := searchKey{machine: "server", session: "offline"}
	for _, k := range []searchKey{moved, still} {
		c.search.refusal[k] = searchRefusal{Version: 7, Key: devicewire.RefusalOtherManager}
	}
	c.search.refusal[retired] = searchRefusal{Version: 1, Key: "retired"}
	c.search.retry[offline] = now.Add(time.Minute)

	c.ForgetRefusals() // a logical change
	if _, ok := c.search.refusal[moved]; !ok {
		t.Fatal("a logical change dropped a refusal about another manager's machine")
	}
	if _, ok := c.search.refusal[retired]; ok {
		t.Fatal("a logical change kept a retired segment's refusal")
	}

	var asked []string
	c.RetryOwnershipRefusals(func(machine string) bool {
		asked = append(asked, machine)
		return machine == "laptop"
	})
	if len(asked) != 2 {
		t.Fatalf("asked about %v, want the two refused machines", asked)
	}
	if _, blocked := c.search.refusal[moved]; blocked {
		t.Fatal("a machine that is ours now still waits")
	}
	if _, blocked := c.search.refusal[still]; !blocked {
		t.Fatal("a machine still another manager's stopped waiting")
	}
	if _, ok := c.search.retry[offline]; !ok {
		t.Fatal("an offline machine's wait ended")
	}
}

func TestSearchFetchPassesBackfillLimitAndLazyImages(t *testing.T) {
	base := platformtest.NewBase(t)
	var gotMethod string
	var gotParams map[string]any
	base.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		gotMethod = method
		if m, ok := params.(map[string]any); ok {
			gotParams = m
		}
		return searchPage{}, nil
	})
	c := New(&fakeHost{FakeBase: base})
	if _, err := c.searchFetch(context.Background(), "m1", "s1", 42); err != nil {
		t.Fatalf("searchFetch failed: %v", err)
	}
	if gotMethod != assistantwire.DeviceSessionItems {
		t.Fatalf("method = %q, want %q", gotMethod, assistantwire.DeviceSessionItems)
	}
	limit, _ := gotParams["limit"].(int)
	if limit < 200 || limit != searchPageLimit {
		t.Fatalf("limit = %v, want %d (>= 200 for backfill classification)", gotParams["limit"], searchPageLimit)
	}
	if gotParams["after_seq"] != 42 || gotParams["lazy_images"] != true {
		t.Fatalf("params = %#v, want after_seq=42 and lazy_images=true", gotParams)
	}
}

func TestSearchSweepTreatsMissingMachineAsPermanentBackoff(t *testing.T) {
	base := platformtest.NewBase(t)
	base.SetDevices(assistantwire.Device{ID: "server", Online: true})
	var inventoryCalls int
	base.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
			inventoryCalls++
			return map[string]any{
				"devices":  []assistantwire.Device{{ID: "server", Online: true}},
				"complete": true,
				"others":   []string{"pending-box"},
			}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
	var calls int
	h := &fakeHost{
		FakeBase: base,
		list: []proto.Session{
			{
				SessionID: "old-chat-1",
				MachineID: "deleted-box",
				UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
			},
			{
				SessionID: "old-chat-2",
				MachineID: "deleted-box",
				UpdatedAt: time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC),
			},
			{
				SessionID: "pending-chat",
				MachineID: "pending-box",
				UpdatedAt: time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC),
			},
			{
				SessionID: "known-chat",
				MachineID: "server",
				UpdatedAt: time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC),
			},
		},
	}
	c := New(h)
	c.search.store = emptyIndex{}
	c.search.fetch = func(_ context.Context, machine, _ string, _ int) (searchPage, error) {
		calls++
		return searchPage{}, fmt.Errorf("%w %q", assistantwire.ErrNoDevice, machine)
	}
	c.searchSweep(context.Background())
	if calls != 4 {
		t.Fatalf("calls = %d, want 4", calls)
	}
	if inventoryCalls != 1 {
		t.Fatalf("inventoryCalls = %d, want 1 (memoized per sweep)", inventoryCalls)
	}
	for _, sid := range []string{"old-chat-1", "old-chat-2"} {
		k := searchKey{machine: "deleted-box", session: sid}
		c.search.mu.Lock()
		r, ok := c.search.refusal[k]
		_, scheduled := c.search.retry[k]
		c.search.mu.Unlock()
		if !ok || r.Key != assistantwire.CodeNoDevice || scheduled {
			t.Fatalf("%s: expected no_device without a deadline, got refusal=%+v scheduled=%v ok=%v", sid, r, scheduled, ok)
		}
	}
	for _, k := range []searchKey{
		{machine: "pending-box", session: "pending-chat"},
		{machine: "server", session: "known-chat"},
	} {
		c.search.mu.Lock()
		_, refused := c.search.refusal[k]
		retryAt := c.search.retry[k]
		c.search.mu.Unlock()
		if refused {
			t.Fatalf("%+v: expected transient retry, got permanent refusal", k)
		}
		if d := time.Until(retryAt); d <= 0 || d > searchRetryAfter+time.Second {
			t.Fatalf("%+v: retry wait = %s, want <= %s", k, d, searchRetryAfter)
		}
	}

	// Re-adding a previously removed machine wakes its wait immediately on ownership refresh.
	c.RetryOwnershipRefusals(func(machine string) bool { return machine == "deleted-box" })
	c.search.mu.Lock()
	_, blocked := c.search.refusal[searchKey{machine: "deleted-box", session: "old-chat-1"}]
	c.search.mu.Unlock()
	if blocked {
		t.Fatal("re-added machine still waited after RetryOwnershipRefusals")
	}
}

func TestSearchSweepKeepsBareNoDeviceTransientWhenInventoryIncomplete(t *testing.T) {
	base := platformtest.NewBase(t)
	base.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
			return map[string]any{
				"devices":  []assistantwire.Device{},
				"complete": false,
				"others":   []string{},
			}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
	h := &fakeHost{
		FakeBase: base,
		list: []proto.Session{{
			SessionID: "warming-chat",
			MachineID: "new-box",
			UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
		}},
	}
	c := New(h)
	c.search.store = emptyIndex{}
	c.search.fetch = func(_ context.Context, machine, _ string, _ int) (searchPage, error) {
		return searchPage{}, fmt.Errorf("%w %q", assistantwire.ErrNoDevice, machine)
	}
	c.searchSweep(context.Background())
	k := searchKey{machine: "new-box", session: "warming-chat"}
	c.search.mu.Lock()
	_, refused := c.search.refusal[k]
	retryAt := c.search.retry[k]
	c.search.mu.Unlock()
	if refused {
		t.Fatal("incomplete inventory turned bare no_device into permanent refusal")
	}
	if d := time.Until(retryAt); d <= 0 || d > searchRetryAfter+time.Second {
		t.Fatalf("retry wait = %s, want transient <= %s", d, searchRetryAfter)
	}
}

func TestSearchSweepPreservesOtherManagerRefusalWithoutInventoryCall(t *testing.T) {
	base := platformtest.NewBase(t)
	var inventoryCalls int
	base.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList {
			inventoryCalls++
			return map[string]any{"devices": []assistantwire.Device{}, "complete": true, "others": []string{}}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})
	h := &fakeHost{
		FakeBase: base,
		list: []proto.Session{{
			SessionID: "shared-chat",
			MachineID: "peer-box",
			UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
		}},
	}
	c := New(h)
	c.search.store = emptyIndex{}
	c.search.fetch = func(_ context.Context, _, _ string, _ int) (searchPage, error) {
		return searchPage{}, fmt.Errorf("read: %w", otherManagersMachine{})
	}
	c.searchSweep(context.Background())
	if inventoryCalls != 0 {
		t.Fatalf("inventoryCalls = %d, want 0 for explicit other-manager refusal", inventoryCalls)
	}
	k := searchKey{machine: "peer-box", session: "shared-chat"}
	c.search.mu.Lock()
	r, ok := c.search.refusal[k]
	c.search.mu.Unlock()
	if !ok || r.Key != devicewire.RefusalOtherManager {
		t.Fatalf("refusal = %+v (ok=%v), want key %q", r, ok, devicewire.RefusalOtherManager)
	}
}

func TestSearchRefusalSurvivesRestartUntilVersionChanges(t *testing.T) {
	c, h, feed, st := indexRig(t, "trip")
	ctx := t.Context()
	now := time.Now()
	c.search.now = func() time.Time { return now }
	feed.items["trip"] = longConversation(1, "weekend")
	feed.fail = &rpc.Error{Code: "private_segment"}
	c.searchSweep(ctx)
	for _, gap := range []time.Duration{5 * time.Minute, 80 * time.Minute, 24 * time.Hour} {
		now = now.Add(gap)
		c.searchSweep(ctx)
	}
	c = New(h)
	c.UseIndexFakes(feed.fetch, st)
	c.searchSweep(ctx)
	if got := feed.attemptCount("trip"); got != 1 || len(h.Logs()) != 0 {
		t.Fatalf("unchanged refusal: attempts=%d logs=%v", got, h.Logs())
	}
	h.list[0].Rev++
	c.searchSweep(ctx)
	if cur, ok := st.cursor(true, "trip"); !ok || cur.AfterSeq != 1 || feed.attemptCount("trip") != 2 {
		t.Fatalf("changed conversation: cursor=%+v attempts=%d", cur, feed.attemptCount("trip"))
	}
}

func TestSearchRefusalRechecksOnlyChangedOwner(t *testing.T) {
	_, h, feed, st := indexRig(t, "trip")
	owners := map[[2]string]*db.LogicalConversation{
		{"server", "trip"}: {MachineID: "server", SessionID: "parent", Epoch: 1},
	}
	cached := func() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation) { return nil, owners }
	aliases := func(machine string) []string { return []string{machine} }
	c := NewWithOwners(h, cached, aliases)
	c.UseIndexFakes(feed.fetch, st)
	feed.items["trip"] = longConversation(1, "weekend")
	c.searchSweep(t.Context())
	h.list[0].Rev++
	feed.fail = &rpc.Error{Code: "private_segment"}
	c.searchSweep(t.Context())
	before := feed.attemptCount("trip")
	c = NewWithOwners(h, cached, aliases)
	c.UseIndexFakes(feed.fetch, st)
	c.searchSweep(t.Context())
	c.ForgetRefusals()
	c.searchSweep(t.Context())
	if feed.attemptCount("trip") != before {
		t.Fatal("restart or unrelated logical change retried a refused cursor")
	}
	delete(owners, [2]string{"server", "trip"})
	c.ForgetRefusals()
	feed.items["trip"] = longConversation(2, "weekend")
	c.searchSweep(t.Context())
	if cur, ok := st.cursor(true, "trip"); !ok || cur.AfterSeq != 2 {
		t.Fatalf("unbound segment did not resume: %+v", cur)
	}
}

func TestSearchRefusalDoesNotBlockRebuild(t *testing.T) {
	c, h, feed, st := indexRig(t, "trip", "other")
	feed.items["trip"] = longConversation(1, "trip")
	feed.items["other"] = longConversation(1, "other")
	c.searchSweep(t.Context())
	feed.items["other"] = longConversation(2, "other")
	refused := 0
	c.UseIndexFakes(func(ctx context.Context, machine, session string, after int) (searchPage, error) {
		if session == "trip" {
			refused++
			return searchPage{}, &rpc.Error{Code: "retired"}
		}
		return feed.fetch(ctx, machine, session, after)
	}, nil)
	st.RequestResetAt(time.Now())
	runSweeps(t, c, func() bool { return st.swaps == 1 })
	restarted := New(h)
	restarted.UseIndexFakes(c.search.fetch, st)
	restarted.searchSweep(t.Context())
	if refused != 1 || len(st.rows(true, "trip")) != 1 || len(st.rows(true, "other")) != 2 {
		t.Fatalf("refusals=%d trip=%v other=%v", refused, st.rows(true, "trip"), st.rows(true, "other"))
	}

	// Removing the live cursor invalidates the saved refusal even at the same version.
	if err := st.DropSearchConversation(t.Context(), "server", "trip"); err != nil {
		t.Fatal(err)
	}
	restarted = New(h)
	restarted.UseIndexFakes(feed.fetch, st)
	restarted.searchSweep(t.Context())
	if len(st.rows(true, "trip")) != 1 {
		t.Fatal("changed cursor did not resume indexing")
	}
}
