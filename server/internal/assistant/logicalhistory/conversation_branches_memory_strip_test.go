package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func legacyBranchItems() []proto.Item {
	legacy := proto.TurnMemoryInjections{{
		Summary: "legacy branch summary",
		Source:  proto.MemoryInjectionSourceLocalKB,
	}}
	return []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "keep branch question", MemoryInjections: legacy},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "keep branch answer", MemoryInjections: legacy},
	}
}

func TestHistoricalBranchItemsStripMemoryInjections(t *testing.T) {
	items := legacyBranchItems()
	got := historicalBranchItems(items, false)
	if len(got) != len(items) {
		t.Fatalf("historicalBranchItems len = %d, want %d", len(got), len(items))
	}
	for i, it := range got {
		if len(it.MemoryInjections) != 0 {
			t.Fatalf("historicalBranchItems[%d] kept MemoryInjections: %+v", i, it)
		}
		if it.ID != items[i].ID || it.Seq != items[i].Seq || it.Role != items[i].Role || it.Kind != items[i].Kind || it.Text != items[i].Text {
			t.Fatalf("historicalBranchItems[%d] changed content: %+v, want %+v", i, it, items[i])
		}
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal historical branch items: %v", err)
	}
	if strings.Contains(string(raw), "memory_injections") || strings.Contains(string(raw), "legacy branch summary") {
		t.Fatalf("historical branch items leaked legacy capsule: %s", raw)
	}
}

func TestCommittedBranchRouteStripsMemoryInjections(t *testing.T) {
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	c.Routes()
	ctx := t.Context()
	if _, err := c.SnapshotBranch(ctx, db.ConversationBranchSnapshot{
		ID:             "br_legacy",
		GroupID:        "bg_legacy",
		MachineID:      "server",
		SessionID:      "main-chat",
		AnchorItemID:   "u0#0",
		ReplacedItemID: "u1#0",
		Kind:           proto.BranchKindRewind,
		SourceHistory:  "h1",
		Items:          legacyBranchItems(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CommitPendingBranch(ctx, "br_legacy"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc(assistantwire.RouteConversationBranch, base.Route(assistantwire.RouteConversationBranch))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/server/main-chat/branches/br_legacy", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("branch route status = %d, body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if strings.Contains(body, "memory_injections") || strings.Contains(body, "legacy branch summary") {
		t.Fatalf("branch route leaked legacy capsule: %s", body)
	}
	var resp assistantwire.ConversationBranchResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode branch response: %v", err)
	}
	if len(resp.Items) != 2 || resp.Items[0].Text != "keep branch question" || resp.Items[1].Text != "keep branch answer" {
		t.Fatalf("branch route changed content: %+v", resp.Items)
	}
	for i, it := range resp.Items {
		if len(it.MemoryInjections) != 0 {
			t.Fatalf("branch route item[%d] kept MemoryInjections: %+v", i, it)
		}
	}
}

type memorySubtreeNode struct {
	ports.Devices
	items []proto.Item
}

func (n *memorySubtreeNode) CallNode(_ context.Context, _ string, method string, _ json.RawMessage) (json.RawMessage, error) {
	if method == assistantwire.DeviceSessionBranchSubtree {
		return json.Marshal(map[string]any{"items": n.items, "partial": false})
	}
	return json.RawMessage(`{}`), nil
}

func TestNodeBranchSubtreeStripsMemoryInjections(t *testing.T) {
	base := platformtest.NewBase(t)
	node := &memorySubtreeNode{items: legacyBranchItems()}
	c := New(pagedBranchHost{fakeHost{base}, node})
	c.Routes()
	sub, err := c.readNodeSubtree(t.Context(), "server", "main-chat", "root-uuid", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(sub.items) != 2 {
		t.Fatalf("readNodeSubtree items = %d, want 2", len(sub.items))
	}
	for i, it := range sub.items {
		if len(it.MemoryInjections) != 0 {
			t.Fatalf("readNodeSubtree item[%d] kept MemoryInjections: %+v", i, it)
		}
		if it.Text != legacyBranchItems()[i].Text {
			t.Fatalf("readNodeSubtree item[%d] text = %q", i, it.Text)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc(assistantwire.RouteConversationBranch, base.Route(assistantwire.RouteConversationBranch))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/conversations/server/main-chat/branches/node:root-uuid", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("node subtree route status = %d, body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if strings.Contains(body, "memory_injections") || strings.Contains(body, "legacy branch summary") {
		t.Fatalf("node subtree route leaked legacy capsule: %s", body)
	}
	if !strings.Contains(body, "keep branch question") || !strings.Contains(body, "keep branch answer") {
		t.Fatalf("node subtree route changed content: %s", body)
	}
}

type memoryReadBackDevices struct {
	ports.Devices
}

func (d *memoryReadBackDevices) CallNode(_ context.Context, _ string, method string, _ json.RawMessage) (json.RawMessage, error) {
	if method == assistantwire.DeviceSessionItems {
		return json.Marshal(map[string]any{
			"history": "h1",
			"items":   legacyBranchItems(),
		})
	}
	return json.RawMessage(`{}`), nil
}

func TestReadBackStripsMemoryInjections(t *testing.T) {
	base := platformtest.NewBase(t)
	devs := &memoryReadBackDevices{}
	c := New(pagedBranchHost{fakeHost{base}, devs})
	items, history, _ := c.readBack(t.Context(), "server", "main-chat", nil, false, func(items []proto.Item, _ bool) bool {
		return len(items) > 0
	})
	if history != "h1" || len(items) != 2 {
		t.Fatalf("readBack = (history %q, %d items)", history, len(items))
	}
	for i, it := range items {
		if len(it.MemoryInjections) != 0 {
			t.Fatalf("readBack item[%d] kept MemoryInjections: %+v", i, it)
		}
		if it.Text != legacyBranchItems()[i].Text {
			t.Fatalf("readBack item[%d] text = %q", i, it.Text)
		}
	}
}

func TestReadCutReportStripsMemoryInjections(t *testing.T) {
	raw, err := json.Marshal(map[string]any{
		"target_item_id": "u1#0",
		"cut": map[string]any{
			"items": legacyBranchItems(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	report, answer := readCutReport(raw, nil)
	if report.Cut == nil || len(report.Cut.Items) != 2 {
		t.Fatalf("readCutReport cut = %+v", report.Cut)
	}
	if strings.Contains(string(answer), "cut") || strings.Contains(string(answer), "memory_injections") {
		t.Fatalf("rewind answer leaked cut report: %s", answer)
	}
	for i, it := range report.Cut.Items {
		if len(it.MemoryInjections) != 0 || it.Text != legacyBranchItems()[i].Text {
			t.Fatalf("cut item[%d] = %+v, want stripped copy", i, it)
		}
	}
}

func TestArchivedItemStripsMemoryInjections(t *testing.T) {
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	ctx := t.Context()
	if _, err := c.SnapshotBranch(ctx, db.ConversationBranchSnapshot{
		ID:             "br_archived",
		GroupID:        "bg_archived",
		MachineID:      "server",
		SessionID:      "main-chat",
		AnchorItemID:   "u0#0",
		ReplacedItemID: "u1#0",
		Kind:           proto.BranchKindRewind,
		SourceHistory:  "h1",
		Items:          legacyBranchItems(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CommitPendingBranch(ctx, "br_archived"); err != nil {
		t.Fatal(err)
	}
	out, ok := c.ArchivedItem(ctx, "server", json.RawMessage(`{"session_id":"main-chat","item_id":"u1#0"}`), errors.New("missing"))
	if !ok {
		t.Fatal("ArchivedItem did not find the committed branch item")
	}
	text := string(out)
	if strings.Contains(text, "memory_injections") || strings.Contains(text, "legacy branch summary") {
		t.Fatalf("ArchivedItem leaked legacy capsule: %s", text)
	}
	if !strings.Contains(text, "keep branch question") {
		t.Fatalf("ArchivedItem altered content: %s", text)
	}
}

func TestHistoricalBranchItemsStripMemoryInjectionsRapid(t *testing.T) {
	maxItems := 8
	minRuns := 20
	if testing.Short() {
		maxItems = 4
		minRuns = 4
	}
	runs, dirtySeen := 0, 0
	rapid.Check(t, func(rt *rapid.T) {
		runs++
		n := rapid.IntRange(1, maxItems).Draw(rt, "n")
		items := make([]proto.Item, 0, n)
		for i := range n {
			it := proto.Item{
				ID:   fmt.Sprintf("i-%d#0", i),
				Seq:  i + 1,
				Role: rapid.SampledFrom([]string{"user", "assistant"}).Draw(rt, fmt.Sprintf("role_%d", i)),
				Kind: proto.KindText,
				Text: fmt.Sprintf("branch text %d", i),
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("dirty_%d", i)) {
				it.MemoryInjections = proto.TurnMemoryInjections{{
					Summary: fmt.Sprintf("legacy summary %d", i),
					Source:  rapid.SampledFrom([]proto.MemoryInjectionSource{proto.MemoryInjectionSourceLocalKB, proto.MemoryInjectionSourceExtension, proto.MemoryInjectionSourceProjectShared}).Draw(rt, fmt.Sprintf("src_%d", i)),
				}}
				dirtySeen++
			}
			items = append(items, it)
		}
		got := historicalBranchItems(items, false)
		if len(got) != len(items) {
			rt.Fatalf("historicalBranchItems len = %d, want %d", len(got), len(items))
		}
		for i, it := range got {
			if len(it.MemoryInjections) != 0 || it.Text != items[i].Text || it.Role != items[i].Role || it.ID != items[i].ID {
				rt.Fatalf("item[%d] = %+v, want stripped copy of %+v", i, it, items[i])
			}
		}
		raw, err := json.Marshal(got)
		if err != nil {
			rt.Fatalf("marshal: %v", err)
		}
		if strings.Contains(string(raw), "memory_injections") || strings.Contains(string(raw), "legacy summary") {
			rt.Fatalf("leaked legacy capsule: %s", raw)
		}
	})
	if runs < minRuns {
		t.Fatalf("property ran %d times, want at least %d", runs, minRuns)
	}
	if dirtySeen == 0 {
		t.Fatal("property never drew a legacy memory capsule")
	}
}
