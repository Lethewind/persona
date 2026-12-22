package searchindex

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// emptyIndex is an index store that keeps nothing: a sweep reads only its reset count and cursors, and writes pages.
type emptyIndex struct{ searchStore }

func (emptyIndex) SearchReset(context.Context) (int64, error) { return 0, nil }

func (emptyIndex) SearchCursors(context.Context) ([]db.SearchCursorRow, error) { return nil, nil }

func (emptyIndex) PutSearchItems(context.Context, string, string, string, int, []db.SearchItemRow, bool) error {
	return nil
}

// tripNode pages the trip conversation's transcript after a seq, records each read ("session after"), and answers the
// next read with fail, once.
type tripNode struct {
	items []proto.Item
	reads []string
	fail  error
}

func (n *tripNode) fetch(_ context.Context, _, session string, after int) (searchPage, error) {
	n.reads = append(n.reads, fmt.Sprintf("%s %d", session, after))
	if err := n.fail; err != nil {
		n.fail = nil
		return searchPage{}, err
	}
	var page []proto.Item
	for _, it := range n.items {
		if it.Seq > after {
			page = append(page, it)
		}
	}
	return searchPage{Items: page}, nil
}

// otherManagersMachine is the hub's refusal of a machine another manager owns as the manager's bus hands it on (the
// root's TestBusErrorKeepsTheOtherManagerReason pins that busError gives the hub's refusal this code).
type otherManagersMachine struct{}

func (otherManagersMachine) Error() string {
	return `session.items on machine "server": another manager's`
}

func (otherManagersMachine) Unwrap() error { return assistantwire.ErrNoDevice }

func (otherManagersMachine) RefusalCode() string { return devicewire.RefusalOtherManager }

// ownershipRig is the component on the fake Host with one conversation, trip, on this manager's computer, an index
// store that keeps nothing and a node paging trip's two messages; trip has been read once.
func ownershipRig(t *testing.T) (*Component, *fakeHost, *tripNode) {
	t.Helper()
	h := &fakeHost{FakeBase: platformtest.NewBase(t), list: []proto.Session{{SessionID: "trip", Title: "Trip plan", Assistant: true, Rev: 1}}}
	node := &tripNode{items: []proto.Item{
		{ID: "i1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "plan the weekend trip"},
		{ID: "i2#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Here is a plan."},
	}}
	c := New(h)
	c.search.init()
	c.search.fetch, c.search.store = node.fetch, emptyIndex{}
	c.searchSweep(t.Context())
	if !slices.Equal(node.reads, []string{"trip 0"}) {
		t.Fatalf("first sweep reads %v, want trip from the start", node.reads)
	}
	node.reads = nil
	return c, h, node
}

// retryOf is when the index reads machine's conversation session again after a failed read; false when it does not
// wait.
func retryOf(c *Component, machine, session string) (time.Time, bool) {
	c.search.mu.Lock()
	defer c.search.mu.Unlock()
	at, ok := c.search.retry[searchKey{machine, session}]
	return at, ok
}

// A conversation on a machine another manager owns is refused by the hub. Its read stays blocked without a deadline
// even as the conversation changes, and resumes as soon as the machine becomes this manager's.
func TestSearchWaitsForAnotherManagersMachine(t *testing.T) {
	c, h, node := ownershipRig(t)
	ctx := t.Context()
	node.fail = otherManagersMachine{}
	h.list[0].Rev = 2
	c.searchSweep(ctx)
	if at, ok := retryOf(c, "server", "trip"); ok {
		t.Fatalf("refusal has a retry deadline %v", at)
	}
	for rev := int64(3); rev <= 5; rev++ {
		h.list[0].Rev = rev
		c.searchSweep(ctx)
	}
	if !slices.Equal(node.reads, []string{"trip 2"}) {
		t.Fatalf("reads %v, want the one refused read while the conversation changed", node.reads)
	}

	c.RetryOwnershipRefusals(func(string) bool { return false }) // nothing moved here
	c.searchSweep(ctx)
	if len(node.reads) != 1 {
		t.Fatalf("reads %v after a change that moved no machine here", node.reads)
	}
	c.RetryOwnershipRefusals(func(machine string) bool { return machine == "server" })
	c.searchSweep(ctx)
	if !slices.Equal(node.reads, []string{"trip 2", "trip 2"}) {
		t.Fatalf("reads %v, want one more once the machine is this manager's", node.reads)
	}
}

// A machine that becomes this manager's while a read of it is out: the stale refusal that read brings back does not
// start a wait, so the next sweep reads it.
func TestSearchOwnershipChangeDuringARead(t *testing.T) {
	c, h, node := ownershipRig(t)
	c.search.fetch = func(ctx context.Context, machine, session string, after int) (searchPage, error) {
		if session == "trip" {
			c.RetryOwnershipRefusals(func(string) bool { return true })
			return searchPage{}, otherManagersMachine{}
		}
		return node.fetch(ctx, machine, session, after)
	}
	h.list[0].Rev = 2
	c.searchSweep(t.Context())
	if at, ok := retryOf(c, "server", "trip"); ok && at.After(time.Now()) {
		t.Fatalf("a stale refusal set a wait until %v", at)
	}
}
