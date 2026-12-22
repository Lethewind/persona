package searchindex

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/db"
)

// The assistant store keeps one snapshot per index, written only on changed sweeps.
// Refusals are separate from cursors: even a refused first page has no indexed rows.
const refusalSetting = "assistant.search.refusals"

type searchRefusal struct {
	Key        string
	Version    int64
	Owner      [2]string
	Epoch      int64
	OwnerKnown bool
	History    string
	AfterSeq   int
}

type refusalSnapshot struct {
	Reset int64
	Rows  map[string]map[string]searchRefusal
}

// NewWithOwners resolves physical aliases against one cached logical snapshot per sweep.
func NewWithOwners(h Host, cached func() ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation), aliases func(string) []string) *Component {
	c := New(h)
	c.search.owners = func() conversationhistory.LogicalLookup {
		_, index := cached()
		if index == nil {
			return nil
		}
		return conversationhistory.IndexLookup(index, aliases)
	}
	return c
}

func refusalOwner(lookup conversationhistory.LogicalLookup, k searchKey) ([2]string, int64, bool) {
	if lookup == nil {
		return [2]string{}, 0, false
	}
	row, err := lookup(k.machine, k.session)
	if row == nil || err != nil {
		return [2]string{}, 0, err == nil
	}
	return [2]string{row.MachineID, row.SessionID}, row.Epoch, true
}

func (r searchRefusal) sameOwner(lookup conversationhistory.LogicalLookup, k searchKey) bool {
	owner, epoch, known := refusalOwner(lookup, k)
	return !known || owner == r.Owner && epoch == r.Epoch
}

func (x *searchIndex) clearRefusal(k searchKey) {
	if _, ok := x.refusal[k]; ok {
		delete(x.refusal, k)
		x.refusalsDirty = true
	}
}

func (c *Component) restoreRefusals(ctx context.Context, reset int64) {
	var snap refusalSnapshot
	if ok, err := c.host.Store().Setting(ctx, refusalSetting, &snap); err != nil {
		c.host.Logf("assistant: search index: load refusals: %v", err)
		return
	} else if !ok || snap.Reset != reset {
		return
	}
	mine := c.host.Hello(ctx).Assistant.Machines
	c.search.mu.Lock()
	defer c.search.mu.Unlock()
	for machine, sessions := range snap.Rows {
		for id, r := range sessions {
			k := searchKey{machine, id}
			cur := c.search.cursors[k]
			if cur.history != r.History || cur.afterSeq != r.AfterSeq || (isMachineRefusalKey(r.Key) && slices.Contains(mine, machine)) {
				c.search.refusalsDirty = true
				continue
			}
			c.search.refusal[k] = r
		}
	}
}

func (c *Component) saveRefusals(ctx context.Context) {
	c.search.mu.Lock()
	if !c.search.refusalsDirty {
		c.search.mu.Unlock()
		return
	}
	snap := refusalSnapshot{Reset: c.search.reset, Rows: map[string]map[string]searchRefusal{}}
	for k, r := range c.search.refusal {
		if snap.Rows[k.machine] == nil {
			snap.Rows[k.machine] = map[string]searchRefusal{}
		}
		cur := c.search.cursors[k]
		r.History, r.AfterSeq = cur.history, cur.afterSeq
		snap.Rows[k.machine][k.session] = r
	}
	c.search.refusalsDirty = false
	c.search.mu.Unlock()
	if err := c.host.Store().PutSetting(ctx, refusalSetting, snap); err != nil {
		c.search.mu.Lock()
		c.search.refusalsDirty = true
		c.search.mu.Unlock()
		c.host.Logf("assistant: search index: save refusals: %v", err)
	}
}
