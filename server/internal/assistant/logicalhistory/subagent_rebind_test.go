package logicalhistory

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"testing"
	"time"
)

func TestSubagentWatchClonesParamsPayload(t *testing.T) {
	c, _, w, conv := subagentFixture(t)
	raw := json.RawMessage(`{"session_id":"first@new","since_seq":7}`)
	if _, _, err := c.SubagentCall(t.Context(), nil, "m", "session.watch", "first@new", raw); err != nil {
		t.Fatal(err)
	}
	// Caller mutates the input buffer after SubagentCall returns.
	copy(raw, `{"session_id":"first@new","since_seq":9}`)

	conv.Segments[2].State = "retired"
	conv.Segments = append(conv.Segments, logwire.Segment{ID: "s5", Ordinal: 5, MachineID: "m", SessionID: "fifth", State: "active"})
	c.rebindSubagents(t.Context(), conv, conv.Segments[4])
	key := [2]string{"m", "first@new"}
	c.logical.mu.Lock()
	stored := string(c.logical.subagentWatches[key].params)
	c.logical.mu.Unlock()
	if stored != `{"session_id":"first@new","since_seq":7}` {
		t.Fatalf("subagent watch aliased caller buffer: stored=%s (replay=%v)", stored, w.replay)
	}
}

type hookSubagentServices struct {
	*subagentServices
	onWatch func(sessionID string)
}

func (w *hookSubagentServices) PhysicalCall(ctx context.Context, basis PhysicalBasis, epoch int64, lease *HeldLease, machine, method string, params any) (json.RawMessage, error) {
	if method == "session.watch" && w.onWatch != nil {
		if p, ok := params.(map[string]any); ok {
			if id, _ := p["session_id"].(string); id != "" {
				w.onWatch(id)
			}
		}
	}
	return w.subagentServices.PhysicalCall(ctx, basis, epoch, lease, machine, method, params)
}

func TestRebindSubagentsReleasesWatchOnConcurrentUnwatch(t *testing.T) {
	c, _, baseW, conv := subagentFixture(t)
	hw := &hookSubagentServices{subagentServices: baseW}
	c.devices, c.historyFeed = hw, hw
	ctx := t.Context()

	if _, _, err := c.SubagentCall(ctx, nil, "m", "session.watch", "first@new", json.RawMessage(`{"session_id":"first@new"}`)); err != nil {
		t.Fatal(err)
	}
	conv.Segments[2].State = "retired"
	conv.Segments = append(conv.Segments, logwire.Segment{ID: "s5", Ordinal: 5, MachineID: "m", SessionID: "fifth", State: "active"})
	*baseW.calls = nil
	// Simulate the client unwatching while rebindSubagents is attaching to the new segment.
	hw.onWatch = func(id string) {
		if id == "fifth@new" {
			hw.onWatch = nil
			_, _ = c.unbindSubagent(&c.logical.subagentWatches, [2]string{"m", "first@new"})
		}
	}
	c.rebindSubagents(ctx, conv, conv.Segments[4])
	if !slices.Contains(*baseW.calls, "session.unwatch fifth@new") {
		t.Fatalf("orphaned watch on new segment was not released after concurrent unwatch: calls=%v", *baseW.calls)
	}
}

func TestProjectSubagentsOrdersExtremeTimestamps(t *testing.T) {
	_, ld, _, conv := subagentFixture(t)
	devs := ld.Devices.(*subagentDevices)
	devs.rows["first"] = proto.Session{
		SessionID: "first",
		Subagents: []proto.Subagent{
			{ID: "old", SessionID: "first@old", StartedAt: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)},
		},
	}
	devs.rows["third"] = proto.Session{
		SessionID: "third",
		Subagents: []proto.Subagent{
			// Outside UnixNano int64 range (> 2262) so UnixNano overflows negative while Compare stays exact.
			{ID: "future", SessionID: "third@future", StartedAt: time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC)},
		},
	}
	row, ok := ld.logicalRow(conv, false)
	if !ok || len(row.Subagents) != 2 {
		t.Fatalf("row=%+v ok=%v", row.Subagents, ok)
	}
	if row.Subagents[0].ID != "future" || row.Subagents[1].ID != "old" {
		t.Fatalf("subagent ordering inverted across UnixNano overflow boundary: %+v", row.Subagents)
	}
}
