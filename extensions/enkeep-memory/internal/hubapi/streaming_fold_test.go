package hubapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func buildParityHubItems() []hubItem {
	base := time.Date(2026, 8, 15, 9, 0, 0, 0, time.UTC)
	ts := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }
	intPtr := func(n int) *int { return &n }
	rawJSON := func(v any) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}

	largePayload := strings.Repeat("orchard crate inspection note; ", 80)

	// Covers: user/agent/notice text, thinking-first work run (verifying fold
	// ID/Seq/At come from the leading thinking item), multi-tool runs crossing
	// page boundaries, duplicate edited file paths and notebook paths, Edit with
	// empty tool_input falling back to hub Text, >10 distinct tool names,
	// is_error and outcome.status=="failed", and a server-folded KindFold
	// adjacent to raw tool work.
	items := []hubItem{
		{ID: "i1", Seq: 1, TS: ts(1), Role: "user", Kind: "text", Text: "Check orchard irrigation valves"},
		{ID: "i2-think", Seq: 2, TS: ts(2), Role: "assistant", Kind: "thinking", Text: "Plan valve check sequence " + largePayload},
		{ID: "i3", Seq: 3, TS: ts(3), Role: "assistant", Kind: "tool_use", ToolName: "Read", ToolUse: "call-1", Input: rawJSON(map[string]any{"path": "/orchard/valves.txt", "pad": largePayload})},
		{ID: "i4", Seq: 4, TS: ts(4), Role: "user", Kind: "tool_result", ToolUse: "call-1", Text: "valve pressure ok " + largePayload},
		{ID: "i5", Seq: 5, TS: ts(5), Role: "assistant", Kind: "tool_use", ToolName: "Edit", ToolUse: "call-2", Input: rawJSON(map[string]any{"file_path": "/orchard/shed.go", "old": "a", "new": "b"})},
		{ID: "i6", Seq: 6, TS: ts(6), Role: "user", Kind: "tool_result", ToolUse: "call-2", Text: "failed edit", IsError: true},
		{ID: "i7", Seq: 7, TS: ts(7), Role: "assistant", Kind: "tool_use", ToolName: "Write", ToolUse: "call-3", Input: rawJSON(map[string]any{"file_path": "/orchard/shed.go"})},
		{ID: "i8", Seq: 8, TS: ts(8), Role: "assistant", Kind: "tool_use", ToolName: "NotebookEdit", ToolUse: "call-4", Input: rawJSON(map[string]any{"notebook_path": "/orchard/log.ipynb"})},
		{ID: "i9", Seq: 9, TS: ts(9), Role: "user", Kind: "tool_result", ToolUse: "call-4", Text: "outcome failure", Outcome: &struct {
			Status string `json:"status"`
		}{Status: "failed"}},
		{ID: "i10", Seq: 10, TS: ts(10), Role: "assistant", Kind: "tool_use", ToolName: "Edit", ToolUse: "call-4b", Text: `{"file_path":"/orchard/fallback.go"}`},
		{ID: "i11", Seq: 11, TS: ts(11), Role: "assistant", Kind: "tool_use", ToolName: "Bash", ToolUse: "call-5", Input: rawJSON(map[string]any{"cmd": "echo harvest", "pad": largePayload})},
		{ID: "i12", Seq: 12, TS: ts(12), Role: "assistant", Kind: "tool_use", ToolName: "Grep", ToolUse: "call-6", Input: rawJSON(map[string]any{"pattern": "valve"})},
		{ID: "i13", Seq: 13, TS: ts(13), Role: "assistant", Kind: "tool_use", ToolName: "Glob", ToolUse: "call-7", Input: rawJSON(map[string]any{"glob": "*.go"})},
		{ID: "i14", Seq: 14, TS: ts(14), Role: "assistant", Kind: "tool_use", ToolName: "MultiEdit", ToolUse: "call-8", Input: rawJSON(map[string]any{"file_path": "/orchard/pump.go"})},
		{ID: "i15", Seq: 15, TS: ts(15), Role: "assistant", Kind: "tool_use", ToolName: "ToolAlpha", ToolUse: "call-9", Input: rawJSON(map[string]any{"k": 1})},
		{ID: "i16", Seq: 16, TS: ts(16), Role: "assistant", Kind: "tool_use", ToolName: "ToolBeta", ToolUse: "call-10", Input: rawJSON(map[string]any{"k": 2})},
		{ID: "i17", Seq: 17, TS: ts(17), Role: "assistant", Kind: "tool_use", ToolName: "ToolGamma", ToolUse: "call-11", Input: rawJSON(map[string]any{"k": 3})},
		{ID: "i18", Seq: 18, TS: ts(18), Role: "assistant", Kind: "tool_use", ToolName: "ToolDelta", ToolUse: "call-12", Input: rawJSON(map[string]any{"k": 4})},
		{ID: "i19", Seq: 19, TS: ts(19), Role: "assistant", Kind: "tool_use", ToolName: "ToolEpsilon", ToolUse: "call-13", Input: rawJSON(map[string]any{"k": 5})},
		{ID: "i20", Seq: 20, TS: ts(20), Role: "assistant", Kind: "text", Text: "Valves checked and shed.go updated."},
		{ID: "i21", Seq: 21, TS: ts(21), Role: "user", Kind: "text", Text: "Relayed reminder", Source: &struct {
			Kind string `json:"kind"`
		}{Kind: "supervision"}},
		{ID: "i22", Seq: 22, TS: ts(22), Role: "assistant", Kind: "fold", Fold: &hubFold{
			Items:   3,
			Tools:   2,
			Through: 24,
			Changes: []struct {
				Path string `json:"path"`
			}{{Path: "/bakery/oven.go"}},
			Errors:    intPtr(1),
			ToolNames: []string{"Bash", "Edit"},
		}},
		{ID: "i25", Seq: 25, TS: ts(25), Role: "assistant", Kind: "tool_use", ToolName: "Bash", ToolUse: "call-14", Input: rawJSON(map[string]any{"cmd": "echo after-server-fold"})},
		{ID: "i26", Seq: 26, TS: ts(26), Role: "user", Kind: "tool_result", ToolUse: "call-14", Text: "boom", IsError: true},
		{ID: "i27", Seq: 27, TS: ts(27), Role: "assistant", Kind: "thinking", Text: "trailing thought at session tail"},
	}
	return items
}

func decodeExpectedRawItems(raw []hubItem) []Item {
	var out []Item
	for _, it := range raw {
		if it.Kind == "fold" && it.Fold == nil {
			continue
		}
		out = append(out, it.item())
	}
	return out
}

type wireHubItem struct {
	ID       string          `json:"id"`
	Seq      int             `json:"seq"`
	TS       time.Time       `json:"ts"`
	Role     string          `json:"role"`
	Kind     string          `json:"kind"`
	Text     string          `json:"text,omitempty"`
	ToolName string          `json:"tool_name,omitempty"`
	ToolUse  string          `json:"tool_use_id,omitempty"`
	Input    json.RawMessage `json:"tool_input,omitempty"`
	IsError  bool            `json:"is_error,omitempty"`
	FullSize int             `json:"full_size,omitempty"`
	From     string          `json:"from,omitempty"`
	Injected *struct {
		Kind string `json:"kind"`
	} `json:"injected,omitempty"`
	Source *struct {
		Kind string `json:"kind"`
	} `json:"source,omitempty"`
	Outcome *struct {
		Status string `json:"status"`
	} `json:"outcome,omitempty"`
	Fold *hubFold `json:"fold,omitempty"`
}

func toWireHubItems(items []hubItem) []wireHubItem {
	if items == nil {
		return nil
	}
	out := make([]wireHubItem, len(items))
	for i, it := range items {
		out[i] = wireHubItem{
			ID:       it.ID,
			Seq:      it.Seq,
			TS:       it.TS,
			Role:     it.Role,
			Kind:     it.Kind,
			Text:     it.Text,
			ToolName: it.ToolName,
			ToolUse:  it.ToolUse,
			Input:    it.Input,
			IsError:  it.IsError,
			FullSize: it.FullSize,
			From:     it.From,
			Injected: it.Injected,
			Source:   it.Source,
			Outcome:  it.Outcome,
			Fold:     it.Fold,
		}
	}
	return out
}

func servePagedHubItems(t *testing.T, all []hubItem, pageSize int, failAtPage int) *httptest.Server {
	t.Helper()
	var reqCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/sessions/m1/s-parity/items" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		pageNo := int(reqCount.Add(1))
		if failAtPage > 0 && pageNo == failAtPage {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"simulated page error","code":"internal"}`))
			return
		}
		q := r.URL.Query()
		if throughStr := q.Get("through_seq"); throughStr != "" {
			from, _ := strconv.Atoi(q.Get("from_seq"))
			through, _ := strconv.Atoi(throughStr)
			var matched []hubItem
			for _, it := range all {
				if it.Seq >= from && it.Seq <= through {
					matched = append(matched, it)
				}
			}
			more := false
			if len(matched) > pageSize {
				matched = matched[:pageSize]
				more = true
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": toWireHubItems(matched), "more": more})
			return
		}
		after, _ := strconv.Atoi(q.Get("after_seq"))
		var rem []hubItem
		for _, it := range all {
			if it.Seq > after {
				rem = append(rem, it)
			}
		}
		moreAfter := false
		if len(rem) > pageSize {
			rem = rem[:pageSize]
			moreAfter = true
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": toWireHubItems(rem), "more_after": moreAfter})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func assertItemsExact(t *testing.T, label string, got, want []Item) {
	t.Helper()
	gotJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("%s: marshal got: %v", label, err)
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("%s: marshal want: %v", label, err)
	}
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Fatalf("%s JSON mismatch:\ngot:  %s\nwant: %s", label, gotJSON, wantJSON)
	}
	if len(got) != len(want) {
		t.Fatalf("%s item count = %d, want %d", label, len(got), len(want))
	}
	for i := range want {
		if (got[i].Fold == nil) != (want[i].Fold == nil) {
			t.Fatalf("%s item[%d] Fold presence mismatch: got=%+v want=%+v", label, i, got[i].Fold, want[i].Fold)
		}
		if want[i].Fold != nil && got[i].Fold.Known != want[i].Fold.Known {
			t.Fatalf("%s item[%d] Fold.Known = %v, want %v", label, i, got[i].Fold.Known, want[i].Fold.Known)
		}
	}
}

// Page-boundary invariance test: compares HTTP.ItemsPaged across page sizes
// 1, 2, 3, 7, 500 and edge cases against hand-written literal expectations
// derived directly from buildParityHubItems() (independent of FoldWork).
func TestHTTPItemsPagedStreamingFoldEquivalence(t *testing.T) {
	all := buildParityHubItems()
	base := time.Date(2026, 8, 15, 9, 0, 0, 0, time.UTC)
	ts := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }

	// Hand-written full folded expectation derived directly from buildParityHubItems:
	// [0] i1 user text
	// [1] fold:i2-think (seq 2..19): 14 tool calls, 2 errors, 4 unique files
	//     (incl. Edit empty tool_input Text fallback /orchard/fallback.go), 10 capped tools
	// [2] i20 agent text
	// [3] i21 notice (source:supervision)
	// [4] i22 server KindFold (seq 22..24, stays separate from trailing raw work)
	// [5] fold:i25 trailing raw work (seq 25..27): 1 call, 1 error, ["Bash"]
	wantAll := []Item{
		{ID: "i1", Seq: 1, At: ts(1), Kind: KindUser, Text: "Check orchard irrigation valves"},
		{ID: "fold:i2-think", Seq: 2, At: ts(2), Kind: KindFold, Fold: &Fold{
			From: 2, To: 19, Calls: 14, Errors: 2, Known: true,
			Files: []string{"/orchard/shed.go", "/orchard/log.ipynb", "/orchard/fallback.go", "/orchard/pump.go"},
			Tools: []string{"Read", "Edit", "Write", "NotebookEdit", "Bash", "Grep", "Glob", "MultiEdit", "ToolAlpha", "ToolBeta"},
		}},
		{ID: "i20", Seq: 20, At: ts(20), Kind: KindAgent, Text: "Valves checked and shed.go updated."},
		{ID: "i21", Seq: 21, At: ts(21), Kind: KindNotice, Text: "Relayed reminder", Notice: "source:supervision"},
		{ID: "i22", Seq: 22, At: ts(22), Kind: KindFold, Fold: &Fold{
			From: 22, To: 24, Calls: 2, Errors: 1, Known: true,
			Files: []string{"/bakery/oven.go"},
			Tools: []string{"Bash", "Edit"},
		}},
		{ID: "fold:i25", Seq: 25, At: ts(25), Kind: KindFold, Fold: &Fold{
			From: 25, To: 27, Calls: 1, Errors: 1, Known: true,
			Tools: []string{"Bash"},
		}},
	}
	// Hand-written partial expectation for all[:8] (seq 1..8, error on page 3 at pageSize=4).
	wantPartial := []Item{
		{ID: "i1", Seq: 1, At: ts(1), Kind: KindUser, Text: "Check orchard irrigation valves"},
		{ID: "fold:i2-think", Seq: 2, At: ts(2), Kind: KindFold, Fold: &Fold{
			From: 2, To: 8, Calls: 4, Errors: 1, Known: true,
			Files: []string{"/orchard/shed.go", "/orchard/log.ipynb"},
			Tools: []string{"Read", "Edit", "Write", "NotebookEdit"},
		}},
	}
	// Hand-written truncated expectation for all[:12] (seq 1..12, 3 pages x 4 items).
	wantTrunc := []Item{
		{ID: "i1", Seq: 1, At: ts(1), Kind: KindUser, Text: "Check orchard irrigation valves"},
		{ID: "fold:i2-think", Seq: 2, At: ts(2), Kind: KindFold, Fold: &Fold{
			From: 2, To: 12, Calls: 7, Errors: 2, Known: true,
			Files: []string{"/orchard/shed.go", "/orchard/log.ipynb", "/orchard/fallback.go"},
			Tools: []string{"Read", "Edit", "Write", "NotebookEdit", "Bash", "Grep"},
		}},
	}

	// Verify FoldWork itself against the hand-written literal expectation.
	assertItemsExact(t, "FoldWork(all)", FoldWork(decodeExpectedRawItems(all), true), wantAll)

	// 1. Page-size matrix across cross-page work runs, thinking-first ID/At,
	// empty tool_input fallback, >10 tools, duplicate files, and server KindFold.
	for _, pageSize := range []int{1, 2, 3, 7, 500} {
		t.Run(fmt.Sprintf("page_size_%d", pageSize), func(t *testing.T) {
			srv := servePagedHubItems(t, all, pageSize, 0)
			h := &HTTP{Base: srv.URL, Token: "tok-parity", Client: srv.Client()}
			got, err := h.ItemsPaged(context.Background(), "m1", "s-parity", ItemsQuery{Fold: true})
			if err != nil {
				t.Fatalf("ItemsPaged(pageSize=%d): %v", pageSize, err)
			}
			if got.Truncated {
				t.Fatalf("ItemsPaged(pageSize=%d): unexpected Truncated=true", pageSize)
			}
			assertItemsExact(t, fmt.Sprintf("pageSize=%d", pageSize), got.Items, wantAll)
		})
	}

	// 2. Mid-pagination HTTP error returns exact partial folded items and page count.
	t.Run("mid_pagination_error_partial_folded_parity", func(t *testing.T) {
		const pageSize = 4
		srv := servePagedHubItems(t, all, pageSize, 3) // fails on page 3 after delivering 8 items (open work run at tail of page 2)
		h := &HTTP{Base: srv.URL, Token: "tok-parity", Client: srv.Client()}
		got, err := h.ItemsPaged(context.Background(), "m1", "s-parity", ItemsQuery{Fold: true})
		if err == nil {
			t.Fatal("expected mid-pagination HTTP error, got nil")
		}
		if got.Pages != 2 {
			t.Fatalf("Pages = %d, want 2", got.Pages)
		}
		assertItemsExact(t, "mid_pagination_error", got.Items, wantPartial)
	})

	// 3. Page-cap truncation returns Truncated=true and exact folded items up to cap.
	t.Run("page_cap_truncation_folded_parity", func(t *testing.T) {
		origCap := maxItemPages
		maxItemPages = 3
		t.Cleanup(func() { maxItemPages = origCap })

		const pageSize = 4
		srv := servePagedHubItems(t, all, pageSize, 0)
		h := &HTTP{Base: srv.URL, Token: "tok-parity", Client: srv.Client()}
		got, err := h.ItemsPaged(context.Background(), "m1", "s-parity", ItemsQuery{Fold: true})
		if err != nil {
			t.Fatalf("ItemsPaged truncated err = %v, want nil", err)
		}
		if !got.Truncated || got.Pages != 3 {
			t.Fatalf("got Truncated=%v Pages=%d, want true / 3", got.Truncated, got.Pages)
		}
		assertItemsExact(t, "page_cap_truncation", got.Items, wantTrunc)
	})

	// 4. Empty session preserves nil Items slice (marshals to "null", 4 bytes).
	t.Run("empty_session_returns_nil_slice", func(t *testing.T) {
		srv := servePagedHubItems(t, nil, 500, 0)
		h := &HTTP{Base: srv.URL, Token: "tok-parity", Client: srv.Client()}
		got, err := h.ItemsPaged(context.Background(), "m1", "s-parity", ItemsQuery{Fold: true})
		if err != nil {
			t.Fatalf("empty ItemsPaged: %v", err)
		}
		if got.Items != nil {
			t.Fatalf("empty session Items = %#v, want nil", got.Items)
		}
		raw, _ := json.Marshal(got.Items)
		if string(raw) != "null" {
			t.Fatalf("empty session JSON = %q, want \"null\"", raw)
		}
	})

	// 5. Unfolded From..Through segment preserves full tool_use/tool_result/thinking text.
	t.Run("unfolded_segment_preserves_full_tool_fields", func(t *testing.T) {
		srv := servePagedHubItems(t, all, 2, 0)
		h := &HTTP{Base: srv.URL, Token: "tok-parity", Client: srv.Client()}
		got, err := h.ItemsPaged(context.Background(), "m1", "s-parity", ItemsQuery{From: 2, Through: 6})
		if err != nil {
			t.Fatalf("unfolded ItemsPaged: %v", err)
		}
		wantSeg := decodeExpectedRawItems(all[1:6])
		assertItemsExact(t, "unfolded_segment", got.Items, wantSeg)
	})

	// 6. Malformed nil-fold sentinel accompanied by valid items on the same page
	// is skipped cleanly without corrupting surrounding folds.
	t.Run("nil_fold_sentinel_skipped", func(t *testing.T) {
		withNilFold := make([]hubItem, 0, len(all)+1)
		withNilFold = append(withNilFold, all[:21]...)
		withNilFold = append(withNilFold, hubItem{ID: "i21-nil", Seq: 21, TS: all[20].TS, Role: "assistant", Kind: "fold", Fold: nil})
		withNilFold = append(withNilFold, all[21:]...)
		srv := servePagedHubItems(t, withNilFold, 5, 0)
		h := &HTTP{Base: srv.URL, Token: "tok-parity", Client: srv.Client()}
		got, err := h.ItemsPaged(context.Background(), "m1", "s-parity", ItemsQuery{Fold: true})
		if err != nil {
			t.Fatalf("nil-fold ItemsPaged: %v", err)
		}
		assertItemsExact(t, "nil_fold_sentinel", got.Items, wantAll)
	})

	// 7. Wire JSON carrying explicit `"tool_input": null` on Edit does not fall
	// back to Text (matches hubItem.item() where len(RawMessage("null")) == 4).
	t.Run("null_tool_input_matches_unfolded_item_decode", func(t *testing.T) {
		const rawPayload = `{"items":[` +
			`{"id":"n1","seq":1,"ts":"2026-08-15T09:00:01Z","role":"user","kind":"text","text":"Check null tool_input"},` +
			`{"id":"n2","seq":2,"ts":"2026-08-15T09:00:02Z","role":"assistant","kind":"tool_use","tool_name":"Edit","tool_use_id":"c1","tool_input":null,"text":"{\"file_path\":\"/orchard/should-not-fallback.go\"}"},` +
			`{"id":"n3","seq":3,"ts":"2026-08-15T09:00:03Z","role":"assistant","kind":"tool_use","tool_name":"Edit","tool_use_id":"c2","tool_input":{"file_path":"/orchard/kept.go"}},` +
			`{"id":"n4","seq":4,"ts":"2026-08-15T09:00:04Z","role":"assistant","kind":"text","text":"Done."}` +
			`],"more_after":false,"more":false}`
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/sessions/m1/s-null/items" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(rawPayload))
		}))
		defer srv.Close()

		h := &HTTP{Base: srv.URL, Token: "tok-parity", Client: srv.Client()}
		folded, err := h.ItemsPaged(context.Background(), "m1", "s-null", ItemsQuery{Fold: true})
		if err != nil {
			t.Fatalf("folded ItemsPaged: %v", err)
		}
		wantFolded := []Item{
			{ID: "n1", Seq: 1, At: ts(1), Kind: KindUser, Text: "Check null tool_input"},
			{ID: "fold:n2", Seq: 2, At: ts(2), Kind: KindFold, Fold: &Fold{
				From: 2, To: 3, Calls: 2, Errors: 0, Known: true,
				Files: []string{"/orchard/kept.go"},
				Tools: []string{"Edit"},
			}},
			{ID: "n4", Seq: 4, At: ts(4), Kind: KindAgent, Text: "Done."},
		}
		assertItemsExact(t, "null_tool_input_folded", folded.Items, wantFolded)

		unfolded, err := h.ItemsPaged(context.Background(), "m1", "s-null", ItemsQuery{From: 1, Through: 4})
		if err != nil {
			t.Fatalf("unfolded ItemsPaged: %v", err)
		}
		if len(unfolded.Items) != 4 || unfolded.Items[1].Text != "null" {
			t.Fatalf("unfolded null tool_input item = %+v, want Text=\"null\"", unfolded.Items)
		}
	})

	// 8. Open work run at tail of page 1 followed by an empty page 2 flushes cleanly.
	t.Run("open_work_run_followed_by_empty_page", func(t *testing.T) {
		var reqs atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/sessions/m1/s-empty-tail/items" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			switch reqs.Add(1) {
			case 1:
				page1 := []hubItem{
					{ID: "e1", Seq: 1, TS: ts(1), Role: "user", Kind: "text", Text: "Inspect shed hinge"},
					{ID: "e2-think", Seq: 2, TS: ts(2), Role: "assistant", Kind: "thinking", Text: "check hinge"},
					{ID: "e3", Seq: 3, TS: ts(3), Role: "assistant", Kind: "tool_use", ToolName: "Edit", ToolUse: "ce1", Input: json.RawMessage(`{"file_path":"/orchard/shed.go"}`)},
					{ID: "e4", Seq: 4, TS: ts(4), Role: "user", Kind: "tool_result", ToolUse: "ce1", Text: "err", IsError: true},
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"items": toWireHubItems(page1), "more_after": true})
			case 2:
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "more_after": false})
			default:
				w.WriteHeader(http.StatusInternalServerError)
			}
		}))
		defer srv.Close()

		h := &HTTP{Base: srv.URL, Token: "tok-parity", Client: srv.Client()}
		got, err := h.ItemsPaged(context.Background(), "m1", "s-empty-tail", ItemsQuery{Fold: true})
		if err != nil {
			t.Fatalf("ItemsPaged: %v", err)
		}
		if got.Truncated || got.Pages != 2 || reqs.Load() != 2 {
			t.Fatalf("got Truncated=%v Pages=%d reqs=%d, want false / 2 / 2", got.Truncated, got.Pages, reqs.Load())
		}
		want := []Item{
			{ID: "e1", Seq: 1, At: ts(1), Kind: KindUser, Text: "Inspect shed hinge"},
			{ID: "fold:e2-think", Seq: 2, At: ts(2), Kind: KindFold, Fold: &Fold{
				From: 2, To: 4, Calls: 1, Errors: 1, Known: true,
				Files: []string{"/orchard/shed.go"},
				Tools: []string{"Edit"},
			}},
		}
		assertItemsExact(t, "open_work_run_followed_by_empty_page", got.Items, want)
	})

	// 9. Stalled pagination cursor (last <= prevLast) flushes open work run and stops with Truncated=true.
	t.Run("stalled_cursor_last_le_prevLast_flushes_and_truncates", func(t *testing.T) {
		var reqs atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/sessions/m1/s-stalled/items" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			switch reqs.Add(1) {
			case 1:
				page1 := []hubItem{
					{ID: "s1", Seq: 1, TS: ts(1), Role: "user", Kind: "text", Text: "Check stalled pagination"},
					{ID: "s2", Seq: 2, TS: ts(2), Role: "assistant", Kind: "tool_use", ToolName: "Edit", ToolUse: "cs1", Input: json.RawMessage(`{"file_path":"/orchard/a.go"}`)},
					{ID: "s3", Seq: 3, TS: ts(3), Role: "user", Kind: "tool_result", ToolUse: "cs1", Text: "ok"},
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"items": toWireHubItems(page1), "more_after": true})
			case 2:
				// Server fails to advance cursor and returns seq <= prevLast (3).
				page2 := []hubItem{
					{ID: "s2b", Seq: 2, TS: ts(2), Role: "assistant", Kind: "tool_use", ToolName: "Write", ToolUse: "cs2", Input: json.RawMessage(`{"file_path":"/orchard/b.go"}`)},
					{ID: "s3b", Seq: 3, TS: ts(3), Role: "user", Kind: "tool_result", ToolUse: "cs2", Text: "failed", IsError: true},
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"items": toWireHubItems(page2), "more_after": true})
			default:
				w.WriteHeader(http.StatusInternalServerError)
			}
		}))
		defer srv.Close()

		h := &HTTP{Base: srv.URL, Token: "tok-parity", Client: srv.Client()}
		got, err := h.ItemsPaged(context.Background(), "m1", "s-stalled", ItemsQuery{Fold: true})
		if err != nil {
			t.Fatalf("ItemsPaged: %v", err)
		}
		if !got.Truncated || got.Pages != 2 || reqs.Load() != 2 {
			t.Fatalf("got Truncated=%v Pages=%d reqs=%d, want true / 2 / 2", got.Truncated, got.Pages, reqs.Load())
		}
		want := []Item{
			{ID: "s1", Seq: 1, At: ts(1), Kind: KindUser, Text: "Check stalled pagination"},
			{ID: "fold:s2", Seq: 2, At: ts(2), Kind: KindFold, Fold: &Fold{
				From: 2, To: 3, Calls: 2, Errors: 1, Known: true,
				Files: []string{"/orchard/a.go", "/orchard/b.go"},
				Tools: []string{"Edit", "Write"},
			}},
		}
		assertItemsExact(t, "stalled_cursor_last_le_prevLast", got.Items, want)
	})
}

// Structural retention probe (fails on baseline upfront accumulation and passes
// with streaming cross-page folding): serves 40 pages x 500 raw work items
// (~40 MiB of raw tool inputs/outputs) and inspects live reachable HeapAlloc
// after runtime.GC() when page 40 is requested.
func TestHTTPItemsPagedStreamingFoldBoundedLiveHeap(t *testing.T) {
	const (
		totalPages = 40
		pageSize   = 500
		totalItems = totalPages * pageSize // 20,000
	)
	pad := strings.Repeat("greenhouse-bench-tool-payload-", 70) // ~2.1 KiB
	baseTS := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)

	var baseHeap uint64
	var page40HeapDelta int64
	var sawPage40 atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/sessions/m1/s-big/items" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		after, _ := strconv.Atoi(r.URL.Query().Get("after_seq"))
		startSeq := after + 1
		endSeq := min(after+pageSize, totalItems)
		if startSeq > totalItems {
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "more_after": false})
			return
		}
		if endSeq == totalItems {
			runtime.GC()
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			page40HeapDelta = int64(ms.HeapAlloc) - int64(baseHeap)
			sawPage40.Store(true)
		}
		pageItems := make([]map[string]any, 0, endSeq-startSeq+1)
		for seq := startSeq; seq <= endSeq; seq++ {
			ts := baseTS.Add(time.Duration(seq) * time.Millisecond).Format(time.RFC3339Nano)
			switch {
			case seq == 1:
				pageItems = append(pageItems, map[string]any{
					"id": "u1", "seq": seq, "ts": ts, "role": "user", "kind": "text", "text": "Inspect greenhouse roof vents",
				})
			case seq == totalItems:
				pageItems = append(pageItems, map[string]any{
					"id": "a-end", "seq": seq, "ts": ts, "role": "assistant", "kind": "text", "text": "All vents inspected.",
				})
			case seq%2 == 0:
				pageItems = append(pageItems, map[string]any{
					"id": fmt.Sprintf("tu-%d", seq), "seq": seq, "ts": ts, "role": "assistant", "kind": "tool_use",
					"tool_name": "Bash", "tool_use_id": fmt.Sprintf("c-%d", seq),
					"tool_input": map[string]any{"cmd": "check-vent", "pad": pad},
				})
			default:
				pageItems = append(pageItems, map[string]any{
					"id": fmt.Sprintf("tr-%d", seq), "seq": seq, "ts": ts, "role": "user", "kind": "tool_result",
					"tool_use_id": fmt.Sprintf("c-%d", seq-1), "text": pad,
				})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items":      pageItems,
			"more_after": endSeq < totalItems,
		})
	}))
	defer srv.Close()

	h := &HTTP{Base: srv.URL, Token: "tok-probe", Client: srv.Client()}
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	baseHeap = before.HeapAlloc

	got, err := h.ItemsPaged(context.Background(), "m1", "s-big", ItemsQuery{Fold: true})
	if err != nil {
		t.Fatalf("ItemsPaged(s-big): %v", err)
	}
	if !sawPage40.Load() {
		t.Fatal("probe never reached page 40")
	}
	if len(got.Items) != 3 || got.Items[1].Kind != KindFold || got.Items[1].Fold == nil {
		t.Fatalf("expected [user, single fold, agent], got len=%d items=%+v", len(got.Items), got.Items)
	}
	if got.Items[1].Fold.From != 2 || got.Items[1].Fold.To != totalItems-1 || got.Items[1].Fold.Calls != (totalItems-2)/2 {
		t.Fatalf("unexpected fold summary: %+v", got.Items[1].Fold)
	}
	const maxLiveDelta = 8 << 20 // 8 MiB ceiling (baseline keeps ~40+ MiB live; streaming keeps <1 MiB)
	if page40HeapDelta > maxLiveDelta {
		t.Fatalf("live HeapAlloc delta at page 40 = %.2f MiB (want <= %.2f MiB): raw pages retained before folding",
			float64(page40HeapDelta)/(1024*1024), float64(maxLiveDelta)/(1024*1024))
	}
}

// Verifies isEditWriteTool matches strings.ToLower + strings.Contains across
// pure-ASCII mixed case, Unicode U+0130 case folding into "edit"/"write",
// non-matching non-ASCII names, and empty string.
func TestIsEditWriteToolUnicodeAndASCIIParity(t *testing.T) {
	cases := []struct {
		name string
		tool string
		want bool
	}{
		{name: "ascii_edit_title", tool: "Edit", want: true},
		{name: "ascii_write_upper", tool: "WRITE", want: true},
		{name: "ascii_notebook_edit", tool: "NotebookEdit", want: true},
		{name: "ascii_mixed_write", tool: "mcp__orchard__WrItE_file", want: true},
		{name: "ascii_mixed_edit", tool: "MultiEdIt", want: true},
		{name: "ascii_bash_false", tool: "Bash", want: false},
		{name: "ascii_read_false", tool: "Read", want: false},
		{name: "ascii_grep_false", tool: "Grep", want: false},
		{name: "unicode_u0130_edit", tool: "ED\u0130T", want: true},
		{name: "unicode_u0130_write", tool: "WR\u0130TE", want: true},
		{name: "unicode_u0130_notebook_edit", tool: "NotebookEd\u0130t", want: true},
		{name: "unicode_u0130_prefixed_write", tool: "mcp__wr\u0130te_note", want: true},
		{name: "unicode_cjk_non_match", tool: "果园工具", want: false},
		{name: "unicode_latin_non_match", tool: "B\u00e4sh", want: false},
		{name: "unicode_u0130_non_match", tool: "R\u0130AD", want: false},
		{name: "empty_string", tool: "", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isEditWriteTool(tc.tool); got != tc.want {
				t.Fatalf("isEditWriteTool(%q) = %v, want %v", tc.tool, got, tc.want)
			}
		})
	}

	// End-to-end check through FoldWork: U+0130 edit/write tool names still extract file paths.
	at := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)
	folded := FoldWork([]Item{
		{ID: "u1", Seq: 1, At: at, Kind: KindToolUse, Tool: "ED\u0130T", Text: `{"file_path":"/orchard/unicode-edit.go"}`},
		{ID: "u2", Seq: 2, At: at.Add(time.Second), Kind: KindToolUse, Tool: "WR\u0130TE", Text: `{"file_path":"/orchard/unicode-write.go"}`},
		{ID: "u3", Seq: 3, At: at.Add(2 * time.Second), Kind: KindToolUse, Tool: "果园工具", Text: `{"file_path":"/orchard/ignored.go"}`},
	}, true)
	want := []Item{
		{ID: "fold:u1", Seq: 1, At: at, Kind: KindFold, Fold: &Fold{
			From: 1, To: 3, Calls: 3, Errors: 0, Known: true,
			Files: []string{"/orchard/unicode-edit.go", "/orchard/unicode-write.go"},
			Tools: []string{"ED\u0130T", "WR\u0130TE", "果园工具"},
		}},
	}
	assertItemsExact(t, "unicode_u0130_foldwork", folded, want)
}
