package autofresh

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type probeStore struct {
	*platformtest.MemStore
	durablehistory.PageStore
	history *db.ConversationHistory
	limits  []int
}

func (s *probeStore) ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error) {
	return s.history, nil
}

func (s *probeStore) ConversationItems(_ context.Context, _, _, _ string, _, _, limit int, _ bool) ([]logwire.Item, error) {
	s.limits = append(s.limits, limit)
	rows := make([]logwire.Item, 3)
	for i := range rows {
		rows[i].Item.Compact = &proto.Compact{Trigger: "auto"}
	}
	return rows, nil
}

func TestProbeMetricsReadsHistoryPastOnePage(t *testing.T) {
	policy := segmentrotate.NewPolicy(true, 30, 3, 1000, 60, 30, true, false)
	for _, tt := range []struct {
		name         string
		tail         int
		boundaryOnly bool
		wantReads    int
	}{
		{"below the item threshold", 999, false, 1},
		{"at the item threshold", 1000, false, 0},
		{"early idle still checks compactions", 1000, true, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			base := platformtest.NewBase(t)
			store := &probeStore{MemStore: base.MemStore(), history: &db.ConversationHistory{History: "h1", TailSeq: &tt.tail, Revision: 5}}
			base.SetStore(store)
			component := New(&fakeHost{FakeBase: base})
			seg := segmentrotate.NewActiveSegment(segmentrotate.NewRef("server", "physical"), 5, time.Now()).WithTaskBoundaryOnly(tt.boundaryOnly)
			compactions, items, ok := component.ProbeMetrics(t.Context(), seg, policy)
			if !ok || items != tt.tail || len(store.limits) != tt.wantReads || compactions != 3*tt.wantReads {
				t.Fatalf("got %v, %d items, %d compactions, reads %v", ok, items, compactions, store.limits)
			}
			for _, limit := range store.limits {
				if limit > 500 {
					t.Fatalf("compaction probe requested %d items from durable history, want at most 500", limit)
				}
			}
		})
	}
}

type probeHistoryHost struct {
	logicalhistory.Host
	t    *testing.T
	page durablehistory.Page
}

func (h probeHistoryHost) HistoryAnswer(context.Context, string, string, json.RawMessage) (json.RawMessage, bool, error) {
	return nil, false, nil
}

func (h probeHistoryHost) ReadPhysical(_ context.Context, machine, method string, params any) (json.RawMessage, error) {
	p := params.(map[string]any)
	limit := p["limit"].(int)
	if machine != "server" || method != assistantwire.DeviceSessionItems || p["session_id"] != "physical" ||
		limit < 1 || limit > 500 || p["lazy_images"] != true {
		h.t.Fatalf("unexpected physical probe: %s %s %v", machine, method, p)
	}
	return json.Marshal(h.page)
}

type probeHost struct {
	fakeHost
	history *logicalhistory.Component
}

func (h probeHost) LogicalHistory() *logicalhistory.Component { return h.history }

func TestLiveProbeCountsPastThePageLimit(t *testing.T) {
	for _, tt := range []struct {
		name  string
		page  durablehistory.Page
		items int
	}{
		{"latest page carries a tail", durablehistory.Page{ToSeq: new(1000), Items: []proto.Item{{Seq: 999}}}, 1000},
		{"older runtime carries item positions", durablehistory.Page{Items: []proto.Item{{Seq: 997}, {Seq: 1000}}}, 1000},
		{"older unpositioned items", durablehistory.Page{Items: []proto.Item{{}, {}}}, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			host := probeHost{fakeHost: fakeHost{FakeBase: platformtest.NewBase(t)}, history: logicalhistory.New(probeHistoryHost{t: t, page: tt.page}, nil)}
			component := New(&host)
			seg := segmentrotate.NewActiveSegment(segmentrotate.NewRef("server", "physical"), 0, time.Now())
			policy := (segmentrotate.Config{}).Resolve()
			if _, items, ok := component.ProbeMetrics(t.Context(), seg, policy); !ok || items != tt.items {
				t.Fatalf("live probe = %d, %v, want %d, true", items, ok, tt.items)
			}
		})
	}
}
