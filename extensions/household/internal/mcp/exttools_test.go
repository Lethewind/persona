package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/household/internal/imports"
	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

func extCode(err error) string {
	var ee *ext.Error
	if errors.As(err, &ee) {
		return ee.Code
	}
	return ""
}

func newTestHandler(t *testing.T, samples bool) (*ExtHandler, string, *atomic.Int32) {
	t.Helper()
	dir := t.TempDir()
	st := store.Open(dir)
	if samples {
		st = seeded(t, true).(*store.Store)
		// Use a fresh dir for receipts/imports alongside the seeded store.
		dir = t.TempDir()
	}
	imp := imports.Open(dir)
	var changes atomic.Int32
	h := NewExtHandler(dir, st, imp, shanghai, func() { changes.Add(1) })
	return h, dir, &changes
}

func callExt(t *testing.T, h *ExtHandler, method string, payload any) (any, error) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return h.Handle(context.Background(), method, raw)
}

func TestExtHandlerRoutingAndErrorCodes(t *testing.T) {
	h, _, changes := newTestHandler(t, false)

	// Unknown method -> unknown_method.
	if _, err := callExt(t, h, "bogus", map[string]any{}); extCode(err) != wire.ErrorCodeUnknownMethod {
		t.Fatalf("unknown method code = %q (%v)", extCode(err), err)
	}
	// Unknown contribution across all three methods -> no_contribution.
	for _, method := range []string{"call", "describe"} {
		if _, err := callExt(t, h, method, wire.MCPToolCallParams{Contribution: "household_unknown"}); extCode(err) != wire.ErrorCodeNoContribution {
			t.Fatalf("%s unknown contribution code = %q (%v)", method, extCode(err), err)
		}
	}
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{Contribution: "household_unknown", RequestID: "r1"}); extCode(err) != wire.ErrorCodeNoContribution {
		t.Fatalf("do unknown contribution code = %q (%v)", extCode(err), err)
	}

	// Read tool called with describe/do -> unsupported; write tool called with call -> unsupported.
	for _, tl := range Tools() {
		if tl.Read {
			if _, err := callExt(t, h, "describe", wire.MCPToolCallParams{Contribution: wire.MCPToolName(tl.Name)}); extCode(err) != "unsupported" {
				t.Errorf("%s describe code = %q, want unsupported", tl.Name, extCode(err))
			}
			if _, err := callExt(t, h, "do", wire.MCPToolDoParams{Contribution: wire.MCPToolName(tl.Name), RequestID: "r1"}); extCode(err) != "unsupported" {
				t.Errorf("%s do code = %q, want unsupported", tl.Name, extCode(err))
			}
		} else {
			if _, err := callExt(t, h, "call", wire.MCPToolCallParams{Contribution: wire.MCPToolName(tl.Name)}); extCode(err) != "unsupported" {
				t.Errorf("%s call code = %q, want unsupported", tl.Name, extCode(err))
			}
		}
	}

	// Invalid request_id: empty, spaces, > 64 runes.
	for _, badID := range []string{"", "   ", strings.Repeat("a", 65), strings.Repeat("字", 65)} {
		_, err := callExt(t, h, "do", wire.MCPToolDoParams{
			Contribution: "household_restock",
			Args:         wire.MCPToolArguments(json.RawMessage(`{}`)),
			RequestID:    wire.MCPToolRequestID(badID),
		})
		if extCode(err) != "invalid_params" {
			t.Errorf("request_id %q: code = %q, want invalid_params", badID, extCode(err))
		}
	}

	// Malformed or trailing JSON in envelope and args -> invalid_params.
	if _, err := h.Handle(context.Background(), "call", json.RawMessage(`{"contribution":"household_status"}{}`)); extCode(err) != "invalid_params" {
		t.Fatalf("trailing envelope code = %q (%v)", extCode(err), err)
	}
	if _, err := callExt(t, h, "call", wire.MCPToolCallParams{
		Contribution: "household_list",
		Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"item","unknown_field":1}`)),
	}); extCode(err) != "invalid_params" {
		t.Fatalf("unknown field code = %q (%v)", extCode(err), err)
	}
	if err := decode(json.RawMessage(`{"type":"item"}{"extra":1}`), &struct {
		Type string `json:"type"`
	}{}); extCode(err) != "invalid_params" {
		t.Fatalf("trailing JSON decode code = %q (%v)", extCode(err), err)
	}
	if changes.Load() != 0 {
		t.Fatalf("failed calls must not trigger changed(), got %d", changes.Load())
	}
}

func TestExtHandlerImportPreviewEmptyZeroSideEffect(t *testing.T) {
	dir := t.TempDir()
	st := store.Open(dir)
	imp := imports.Open(dir)
	var changes atomic.Int32
	h := NewExtHandler(dir, st, imp, shanghai, func() { changes.Add(1) })

	// Empty {} (as exttest.CheckMCPTools probes) must return coded invalid_params without touching imports.json.
	_, err := callExt(t, h, "call", wire.MCPToolCallParams{
		Contribution: "household_import_preview",
		Args:         wire.MCPToolArguments(json.RawMessage(`{}`)),
	})
	if extCode(err) != "invalid_params" {
		t.Fatalf("empty preview code = %q (%v), want invalid_params", extCode(err), err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "imports.json")); !os.IsNotExist(statErr) {
		t.Fatalf("empty preview must not create imports.json, stat err = %v", statErr)
	}
	if changes.Load() != 0 {
		t.Fatalf("empty preview must not trigger changed(), got %d", changes.Load())
	}

	// Valid preview writes a draft and triggers changed() once.
	res, err := callExt(t, h, "call", wire.MCPToolCallParams{
		Contribution: "household_import_preview",
		Args:         wire.MCPToolArguments(json.RawMessage(`{"source":"text","lines":[{"title":"香蕉","qty":1,"unit":"把"}]}`)),
	})
	if err != nil {
		t.Fatalf("valid preview: %v", err)
	}
	callRes, ok := res.(wire.MCPToolCallResult)
	if !ok || !strings.Contains(callRes.Text, `"draft_id":"imp-1"`) {
		t.Fatalf("unexpected preview result: %#v", res)
	}
	if changes.Load() != 1 {
		t.Fatalf("valid preview changed count = %d, want 1", changes.Load())
	}
}

func TestExtHandlerDescribeAllNineWriteTools(t *testing.T) {
	dir := t.TempDir()
	st := seeded(t, true)
	imp := imports.Open(dir)
	var changes atomic.Int32
	h := NewExtHandler(dir, st, imp, shanghai, func() { changes.Add(1) })

	// Helper to find an entity id via household_list.
	findID := func(typ, title string) string {
		t.Helper()
		res, err := callExt(t, h, "call", wire.MCPToolCallParams{
			Contribution: "household_list",
			Args:         wire.MCPToolArguments(json.RawMessage(fmt.Sprintf(`{"type":%q}`, typ))),
		})
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Records []map[string]any `json:"records"`
		}
		if err := json.Unmarshal([]byte(res.(wire.MCPToolCallResult).Text), &out); err != nil {
			t.Fatal(err)
		}
		for _, r := range out.Records {
			if r["title"] == title {
				return r["id"].(string)
			}
		}
		t.Fatalf("no %s titled %q", typ, title)
		return ""
	}

	milkID := findID(model.TItem, "纯牛奶")
	buyID := findID(model.TBuy, "洗衣液")
	choreID := findID(model.TChore, "拖地")
	placeID := findID(model.TPlace, "厨房冰箱")

	// Prepare an import draft for apply & discard describe tests.
	preRes, err := callExt(t, h, "call", wire.MCPToolCallParams{
		Contribution: "household_import_preview",
		Args:         wire.MCPToolArguments(json.RawMessage(`{"source":"text","lines":[{"title":"香蕉","qty":1,"unit":"把"}]}`)),
	})
	if err != nil {
		t.Fatal(err)
	}
	var preOut struct {
		DraftID  string `json:"draft_id"`
		Revision int    `json:"revision"`
	}
	if err := json.Unmarshal([]byte(preRes.(wire.MCPToolCallResult).Text), &preOut); err != nil {
		t.Fatal(err)
	}
	changesBeforeDescribe := changes.Load()

	// Validate describe summaries for 8 write tools (undo tested after applying a draft).
	cases := []struct {
		tool     string
		args     string
		contains []string
	}{
		{"household_save", `{"type":"place","title":"阳台柜"}`, []string{"新建位置", "阳台柜"}},
		{"household_save", fmt.Sprintf(`{"id":%q,"title":"大冰箱"}`, placeID), []string{"修改位置", "厨房冰箱", "大冰箱"}},
		{"household_use", fmt.Sprintf(`{"id":%q,"amount":1}`, milkID), []string{"纯牛奶", "1盒"}},
		{"household_restock", `{}`, []string{"一键补货", "纯牛奶"}},
		{"household_purchase", fmt.Sprintf(`{"ids":[%q],"bought":true}`, buyID), []string{"洗衣液", "已买"}},
		{"household_purchase", fmt.Sprintf(`{"ids":[%q],"bought":false}`, buyID), []string{"洗衣液", "不买"}},
		{"household_chore_done", fmt.Sprintf(`{"id":%q}`, choreID), []string{"拖地", "已完成"}},
		{"household_remove", fmt.Sprintf(`{"id":%q}`, placeID), []string{"删除位置", "厨房冰箱", "不可撤销"}},
		{"household_import_apply", fmt.Sprintf(`{"draft_id":%q,"revision":%d}`, preOut.DraftID, preOut.Revision), []string{preOut.DraftID, "香蕉"}},
		{"household_import_discard", fmt.Sprintf(`{"draft_id":%q}`, preOut.DraftID), []string{"放弃", preOut.DraftID}},
	}
	for _, tc := range cases {
		res, err := callExt(t, h, "describe", wire.MCPToolCallParams{
			Contribution: wire.MCPToolName(tc.tool),
			Args:         wire.MCPToolArguments(json.RawMessage(tc.args)),
		})
		if err != nil {
			t.Fatalf("describe %s(%s): %v", tc.tool, tc.args, err)
		}
		dr := res.(wire.MCPToolDescribeResult)
		if strings.TrimSpace(dr.Summary) == "" || utf8.RuneCountInString(dr.Summary) > maxDescribeRunes {
			t.Fatalf("describe %s invalid summary length: %q", tc.tool, dr.Summary)
		}
		for _, sub := range tc.contains {
			if !strings.Contains(dr.Summary, sub) {
				t.Errorf("describe %s summary %q does not contain %q", tc.tool, dr.Summary, sub)
			}
		}
	}

	// Describe must reject missing targets or invalid params before showing any card.
	errCases := []struct {
		tool, args, wantCode string
	}{
		{"household_save", `{}`, "invalid_params"},
		{"household_save", `{"id":"e999","title":"x"}`, "not_found"},
		{"household_use", `{"id":"e999","amount":1}`, "not_found"},
		{"household_use", fmt.Sprintf(`{"id":%q,"amount":0}`, milkID), "invalid_params"},
		{"household_purchase", `{"ids":[]}`, "invalid_params"},
		{"household_purchase", `{"ids":["e999"]}`, "not_found"},
		{"household_chore_done", `{"id":"e999"}`, "not_found"},
		{"household_remove", `{"id":"e999"}`, "not_found"},
		{"household_import_apply", fmt.Sprintf(`{"draft_id":%q,"revision":99}`, preOut.DraftID), "conflict"},
		{"household_import_apply", `{"draft_id":"imp-999","revision":1}`, "not_found"},
		{"household_import_undo", `{}`, "not_found"},
		{"household_import_discard", `{"draft_id":"imp-999"}`, "not_found"},
	}
	for _, tc := range errCases {
		_, err := callExt(t, h, "describe", wire.MCPToolCallParams{
			Contribution: wire.MCPToolName(tc.tool),
			Args:         wire.MCPToolArguments(json.RawMessage(tc.args)),
		})
		if extCode(err) != tc.wantCode {
			t.Errorf("describe %s(%s): code = %q (%v), want %q", tc.tool, tc.args, extCode(err), err, tc.wantCode)
		}
	}
	if changes.Load() != changesBeforeDescribe {
		t.Fatalf("describe must never trigger changed(), got delta %d", changes.Load()-changesBeforeDescribe)
	}

	// Apply the draft, then describe household_import_undo.
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_import_apply",
		Args:         wire.MCPToolArguments(json.RawMessage(fmt.Sprintf(`{"draft_id":%q,"revision":%d}`, preOut.DraftID, preOut.Revision))),
		RequestID:    "req-apply-1",
	}); err != nil {
		t.Fatalf("do import_apply: %v", err)
	}
	undoDescRes, err := callExt(t, h, "describe", wire.MCPToolCallParams{
		Contribution: "household_import_undo",
		Args:         wire.MCPToolArguments(json.RawMessage(`{}`)),
	})
	if err != nil {
		t.Fatalf("describe import_undo: %v", err)
	}
	undoSummary := undoDescRes.(wire.MCPToolDescribeResult).Summary
	if !strings.Contains(undoSummary, "撤销") || !strings.Contains(undoSummary, "香蕉") {
		t.Fatalf("unexpected undo summary: %q", undoSummary)
	}

	// Real long-input describe (valid 1995-rune note + wrapper text > 2000 runes) must safely truncate to <= 2000 runes with ellipsis.
	longNote := strings.Repeat("备", 1995)
	longArgs, _ := json.Marshal(map[string]any{
		"type":   "place",
		"title":  "长备注储物间",
		"values": map[string]any{"note": longNote},
	})
	longDescRes, err := callExt(t, h, "describe", wire.MCPToolCallParams{
		Contribution: "household_save",
		Args:         wire.MCPToolArguments(longArgs),
	})
	if err != nil {
		t.Fatalf("describe long save: %v", err)
	}
	longDesc := longDescRes.(wire.MCPToolDescribeResult).Summary
	if utf8.RuneCountInString(longDesc) != maxDescribeRunes || !strings.HasSuffix(longDesc, "…") || !strings.Contains(longDesc, "长备注储物间") {
		t.Fatalf("long describe len=%d prefix=%q", utf8.RuneCountInString(longDesc), string([]rune(longDesc)[:30]))
	}
}

func TestExtHandlerDoAllNineWriteTools(t *testing.T) {
	dir := t.TempDir()
	st := seeded(t, true)
	imp := imports.Open(dir)
	var changes atomic.Int32
	h := NewExtHandler(dir, st, imp, shanghai, func() { changes.Add(1) })

	findID := func(typ, title string) string {
		t.Helper()
		res, err := callExt(t, h, "call", wire.MCPToolCallParams{
			Contribution: "household_list",
			Args:         wire.MCPToolArguments(json.RawMessage(fmt.Sprintf(`{"type":%q}`, typ))),
		})
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Records []map[string]any `json:"records"`
		}
		if err := json.Unmarshal([]byte(res.(wire.MCPToolCallResult).Text), &out); err != nil {
			t.Fatal(err)
		}
		for _, r := range out.Records {
			if r["title"] == title {
				return r["id"].(string)
			}
		}
		t.Fatalf("no %s titled %q", typ, title)
		return ""
	}

	doWrite := func(reqID, tool, args string) string {
		t.Helper()
		before := changes.Load()
		res, err := callExt(t, h, "do", wire.MCPToolDoParams{
			Contribution: wire.MCPToolName(tool),
			Args:         wire.MCPToolArguments(json.RawMessage(args)),
			RequestID:    wire.MCPToolRequestID(reqID),
		})
		if err != nil {
			t.Fatalf("do %s(%s): %v", tool, args, err)
		}
		if changes.Load() != before+1 {
			t.Fatalf("do %s did not trigger changed() once: before=%d after=%d", tool, before, changes.Load())
		}
		return res.(wire.MCPToolCallResult).Text
	}

	// 1. household_save
	saved := doWrite("all-1", "household_save", `{"type":"place","title":"储藏室"}`)
	var savedOut struct {
		Record struct {
			ID string `json:"id"`
		} `json:"record"`
	}
	if err := json.Unmarshal([]byte(saved), &savedOut); err != nil || savedOut.Record.ID == "" {
		t.Fatalf("save out = %s", saved)
	}
	// 2. household_use
	milkID := findID(model.TItem, "纯牛奶")
	doWrite("all-2", "household_use", fmt.Sprintf(`{"id":%q,"amount":1}`, milkID))
	// 3. household_restock
	doWrite("all-3", "household_restock", `{}`)
	// 4. household_purchase
	buyID := findID(model.TBuy, "洗衣液")
	doWrite("all-4", "household_purchase", fmt.Sprintf(`{"ids":[%q],"bought":true}`, buyID))
	// 5. household_chore_done
	choreID := findID(model.TChore, "拖地")
	doWrite("all-5", "household_chore_done", fmt.Sprintf(`{"id":%q}`, choreID))
	// 6. household_remove
	doWrite("all-6", "household_remove", fmt.Sprintf(`{"id":%q}`, savedOut.Record.ID))

	// Preview draft 1 -> 7. household_import_apply -> 8. household_import_undo
	pre1, err := callExt(t, h, "call", wire.MCPToolCallParams{
		Contribution: "household_import_preview",
		Args:         wire.MCPToolArguments(json.RawMessage(`{"source":"text","lines":[{"title":"香蕉","qty":1,"unit":"把"}]}`)),
	})
	if err != nil {
		t.Fatal(err)
	}
	var p1 struct {
		DraftID  string `json:"draft_id"`
		Revision int    `json:"revision"`
	}
	if err := json.Unmarshal([]byte(pre1.(wire.MCPToolCallResult).Text), &p1); err != nil {
		t.Fatal(err)
	}
	doWrite("all-7", "household_import_apply", fmt.Sprintf(`{"draft_id":%q,"revision":%d}`, p1.DraftID, p1.Revision))
	doWrite("all-8", "household_import_undo", fmt.Sprintf(`{"draft_id":%q}`, p1.DraftID))

	// Preview draft 2 -> 9. household_import_discard
	pre2, err := callExt(t, h, "call", wire.MCPToolCallParams{
		Contribution: "household_import_preview",
		Args:         wire.MCPToolArguments(json.RawMessage(`{"source":"text","lines":[{"title":"苹果","qty":2,"unit":"个"}]}`)),
	})
	if err != nil {
		t.Fatal(err)
	}
	var p2 struct {
		DraftID string `json:"draft_id"`
	}
	if err := json.Unmarshal([]byte(pre2.(wire.MCPToolCallResult).Text), &p2); err != nil {
		t.Fatal(err)
	}
	doWrite("all-9", "household_import_discard", fmt.Sprintf(`{"draft_id":%q}`, p2.DraftID))
}

func TestExtHandlerIdempotencyConcurrencyAndRestart(t *testing.T) {
	dir := t.TempDir()
	st := store.Open(dir)
	imp := imports.Open(dir)
	var changes atomic.Int32
	h := NewExtHandler(dir, st, imp, shanghai, func() { changes.Add(1) })

	// Create an item with qty 10.
	createRes, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_save",
		Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"item","title":"纯牛奶","values":{"qty":10,"unit":"盒"}}`)),
		RequestID:    "req-create-1",
	})
	if err != nil {
		t.Fatalf("create item: %v", err)
	}
	var created struct {
		Record struct {
			ID string `json:"id"`
		} `json:"record"`
	}
	if err := json.Unmarshal([]byte(createRes.(wire.MCPToolCallResult).Text), &created); err != nil {
		t.Fatal(err)
	}
	itemID := created.Record.ID
	if changes.Load() != 1 {
		t.Fatalf("changes = %d, want 1", changes.Load())
	}

	// Failed do must NOT record a receipt: an invalid amount fails, then the same request_id can succeed with valid args.
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_use",
		Args:         wire.MCPToolArguments(json.RawMessage(fmt.Sprintf(`{"id":%q,"amount":0}`, itemID))),
		RequestID:    "req-use-retry",
	}); extCode(err) != "invalid_params" {
		t.Fatalf("failed do code = %q (%v)", extCode(err), err)
	}
	if changes.Load() != 1 {
		t.Fatalf("failed do must not trigger changed(), got %d", changes.Load())
	}

	// Concurrent do calls with the same request_id and canonically equivalent args (different key order/spacing)
	// must serialize, execute only once (10 -> 7, not 10 -> 4 or lower), and trigger changed() only once.
	const workers = 8
	var wg sync.WaitGroup
	results := make([]string, workers)
	errs := make([]error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			args := fmt.Sprintf(`{"id":%q,"amount":3}`, itemID)
			if idx%2 == 1 {
				args = fmt.Sprintf(`{ "amount" : 3 , "id" : %q }`, itemID)
			}
			res, err := callExt(t, h, "do", wire.MCPToolDoParams{
				Contribution: "household_use",
				Args:         wire.MCPToolArguments(json.RawMessage(args)),
				RequestID:    "req-use-retry",
			})
			errs[idx] = err
			if err == nil {
				results[idx] = res.(wire.MCPToolCallResult).Text
			}
		}(i)
	}
	wg.Wait()
	for i := range workers {
		if errs[i] != nil {
			t.Fatalf("worker %d err: %v", i, errs[i])
		}
		if results[i] != results[0] {
			t.Fatalf("worker %d result %s != %s", i, results[i], results[0])
		}
	}
	if !strings.Contains(results[0], `"qty":7`) {
		t.Fatalf("expected qty 7 after single serialized execution, got %s", results[0])
	}
	if changes.Load() != 2 {
		t.Fatalf("changes after concurrent replay = %d, want 2", changes.Load())
	}

	// Same request_id with different args or different contribution -> conflict.
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_use",
		Args:         wire.MCPToolArguments(json.RawMessage(fmt.Sprintf(`{"id":%q,"amount":1}`, itemID))),
		RequestID:    "req-use-retry",
	}); extCode(err) != "conflict" {
		t.Fatalf("conflicting args code = %q (%v), want conflict", extCode(err), err)
	}
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_restock",
		Args:         wire.MCPToolArguments(json.RawMessage(`{}`)),
		RequestID:    "req-use-retry",
	}); extCode(err) != "conflict" {
		t.Fatalf("conflicting contribution code = %q (%v), want conflict", extCode(err), err)
	}

	// Simulate process restart on the same data directory: receipts persisted in mcp_receipts.json keep idempotency.
	var restartChanges atomic.Int32
	h2 := NewExtHandler(dir, store.Open(dir), imports.Open(dir), shanghai, func() { restartChanges.Add(1) })
	replayed, err := callExt(t, h2, "do", wire.MCPToolDoParams{
		Contribution: "household_use",
		Args:         wire.MCPToolArguments(json.RawMessage(fmt.Sprintf(`{"amount":3,"id":%q}`, itemID))),
		RequestID:    "req-use-retry",
	})
	if err != nil {
		t.Fatalf("restart replay: %v", err)
	}
	if replayed.(wire.MCPToolCallResult).Text != results[0] {
		t.Fatalf("restart replay text = %s, want %s", replayed.(wire.MCPToolCallResult).Text, results[0])
	}
	if restartChanges.Load() != 0 {
		t.Fatalf("restart replay must not trigger changed(), got %d", restartChanges.Load())
	}
	if _, err := callExt(t, h2, "do", wire.MCPToolDoParams{
		Contribution: "household_use",
		Args:         wire.MCPToolArguments(json.RawMessage(fmt.Sprintf(`{"id":%q,"amount":9}`, itemID))),
		RequestID:    "req-use-retry",
	}); extCode(err) != "conflict" {
		t.Fatalf("restart conflict code = %q (%v), want conflict", extCode(err), err)
	}
}

func TestExtHandlerStorageErrorIsCoded(t *testing.T) {
	h := NewExtHandler("", fakeStore{viewErr: errors.New("disk gone"), updErr: errors.New("locked")}, imports.Open(""), shanghai, nil)
	if _, err := callExt(t, h, "call", wire.MCPToolCallParams{Contribution: "household_status"}); extCode(err) != "failed" {
		t.Fatalf("read storage error code = %q (%v), want failed", extCode(err), err)
	}
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_restock",
		Args:         wire.MCPToolArguments(json.RawMessage(`{}`)),
		RequestID:    "req-err-1",
	}); extCode(err) != "failed" {
		t.Fatalf("write storage error code = %q (%v), want failed", extCode(err), err)
	}
}

func TestReceiptStoreBounded(t *testing.T) {
	dir := t.TempDir()
	rs := openReceiptStore(dir)
	for i := range maxReceipts + 20 {
		if err := rs.record(toolReceipt{
			RequestID:    fmt.Sprintf("r-%03d", i),
			Contribution: "household_restock",
			ArgsHash:     "abc",
			ResultText:   "{}",
		}); err != nil {
			t.Fatal(err)
		}
	}
	reloaded := openReceiptStore(dir)
	if len(reloaded.entries) != maxReceipts {
		t.Fatalf("reloaded entries = %d, want %d", len(reloaded.entries), maxReceipts)
	}
	if _, found, err := reloaded.lookup("r-000"); err != nil || found {
		t.Fatalf("oldest entry should be evicted: found=%v err=%v", found, err)
	}
	if _, found, err := reloaded.lookup(fmt.Sprintf("r-%03d", maxReceipts+19)); err != nil || !found {
		t.Fatalf("newest entry should be kept: found=%v err=%v", found, err)
	}
}

func TestExtHandlerEnvelopeStrictDecoding(t *testing.T) {
	h, _, changes := newTestHandler(t, false)

	cases := []struct {
		name   string
		method string
		raw    string
	}{
		{"call unknown field", "call", `{"contribution":"household_status","extra":1}`},
		{"call disallowed request_id", "call", `{"contribution":"household_status","request_id":"r1"}`},
		{"call trailing object", "call", `{"contribution":"household_status"}{}`},
		{"call trailing token", "call", `{"contribution":"household_status"} 123`},
		{"call null envelope", "call", `null`},
		{"call array envelope", "call", `[]`},
		{"call empty envelope", "call", ``},
		{"describe unknown field", "describe", `{"contribution":"household_restock","args":{},"extra":true}`},
		{"describe disallowed request_id", "describe", `{"contribution":"household_restock","args":{},"request_id":"r1"}`},
		{"describe trailing object", "describe", `{"contribution":"household_restock","args":{}}{"a":1}`},
		{"describe trailing token", "describe", `{"contribution":"household_restock","args":{}} "tail"`},
		{"describe null envelope", "describe", `null`},
		{"do unknown field", "do", `{"contribution":"household_restock","args":{},"request_id":"r1","extra":"x"}`},
		{"do disallowed review_ticket", "do", `{"contribution":"household_restock","args":{},"request_id":"r1","review_ticket":"t1"}`},
		{"do trailing object", "do", `{"contribution":"household_restock","args":{},"request_id":"r1"}{}`},
		{"do trailing number", "do", `{"contribution":"household_restock","args":{},"request_id":"r1"} 42`},
		{"do null envelope", "do", `null`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := h.Handle(context.Background(), tc.method, json.RawMessage(tc.raw)); extCode(err) != "invalid_params" {
				t.Fatalf("%s(%s): code = %q (%v), want invalid_params", tc.method, tc.raw, extCode(err), err)
			}
		})
	}
	if changes.Load() != 0 {
		t.Fatalf("rejected envelopes must not trigger changed(), got %d", changes.Load())
	}
}

func TestExtHandlerImportPreviewValidationErrorCodes(t *testing.T) {
	dir := t.TempDir()
	st := store.Open(dir)
	imp := imports.Open(dir)
	var changes atomic.Int32
	h := NewExtHandler(dir, st, imp, shanghai, func() { changes.Add(1) })

	tooManyLines := make([]map[string]any, imports.MaxLines+1)
	for i := range tooManyLines {
		tooManyLines[i] = map[string]any{"title": fmt.Sprintf("物品%d", i+1), "qty": 1}
	}

	cases := []struct {
		name string
		args map[string]any
	}{
		{"invalid default_target", map[string]any{"source": "text", "default_target": "pantry", "lines": []map[string]any{{"title": "牛奶", "qty": 1}}}},
		{"invalid mode", map[string]any{"source": "text", "mode": "replace", "lines": []map[string]any{{"title": "牛奶", "qty": 1}}}},
		{"note too long", map[string]any{"source": "text", "note": strings.Repeat("注", imports.NoteMost+1), "lines": []map[string]any{{"title": "牛奶", "qty": 1}}}},
		{"qty zero", map[string]any{"source": "text", "lines": []map[string]any{{"title": "牛奶", "qty": 0}}}},
		{"qty negative", map[string]any{"source": "text", "lines": []map[string]any{{"title": "牛奶", "qty": -2}}}},
		{"qty below minimum", map[string]any{"source": "text", "lines": []map[string]any{{"title": "牛奶", "qty": 0.0001}}}},
		{"qty at upper bound", map[string]any{"source": "text", "lines": []map[string]any{{"title": "牛奶", "qty": 1e6}}}},
		{"too many lines", map[string]any{"source": "text", "lines": tooManyLines}},
		{"empty line title", map[string]any{"source": "text", "lines": []map[string]any{{"title": "   ", "qty": 1}}}},
		{"line title too long", map[string]any{"source": "text", "lines": []map[string]any{{"title": strings.Repeat("名", 101), "qty": 1}}}},
		{"line unit too long", map[string]any{"source": "text", "lines": []map[string]any{{"title": "牛奶", "qty": 1, "unit": strings.Repeat("盒", 11)}}}},
		{"line place too long", map[string]any{"source": "text", "lines": []map[string]any{{"title": "牛奶", "qty": 1, "place": strings.Repeat("柜", 41)}}}},
		{"line category too long", map[string]any{"source": "text", "lines": []map[string]any{{"title": "牛奶", "qty": 1, "category": strings.Repeat("类", 21)}}}},
		{"negative price", map[string]any{"source": "text", "lines": []map[string]any{{"title": "牛奶", "qty": 1, "price": -1}}}},
		{"invalid expires date", map[string]any{"source": "text", "lines": []map[string]any{{"title": "牛奶", "qty": 1, "expires": "2026-99-99"}}}},
		{"invalid bought_on date", map[string]any{"source": "text", "lines": []map[string]any{{"title": "牛奶", "qty": 1, "bought_on": "not-a-date"}}}},
		{"invalid line target", map[string]any{"source": "text", "lines": []map[string]any{{"title": "牛奶", "qty": 1, "target": "freezer"}}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rawArgs, err := json.Marshal(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			_, err = callExt(t, h, "call", wire.MCPToolCallParams{
				Contribution: "household_import_preview",
				Args:         wire.MCPToolArguments(rawArgs),
			})
			if extCode(err) != "invalid_params" {
				t.Fatalf("%s: code = %q (%v), want invalid_params", tc.name, extCode(err), err)
			}
		})
	}
	if _, statErr := os.Stat(filepath.Join(dir, "imports.json")); !os.IsNotExist(statErr) {
		t.Fatalf("invalid previews must not create imports.json, stat err = %v", statErr)
	}
	if changes.Load() != 0 {
		t.Fatalf("invalid previews must not trigger changed(), got %d", changes.Load())
	}

	// Replan with invalid edits must also return invalid_params.
	preRes, err := callExt(t, h, "call", wire.MCPToolCallParams{
		Contribution: "household_import_preview",
		Args:         wire.MCPToolArguments(json.RawMessage(`{"source":"text","lines":[{"title":"香蕉","qty":1,"unit":"把"}]}`)),
	})
	if err != nil {
		t.Fatalf("valid preview: %v", err)
	}
	var preOut struct {
		DraftID string `json:"draft_id"`
	}
	if err := json.Unmarshal([]byte(preRes.(wire.MCPToolCallResult).Text), &preOut); err != nil {
		t.Fatal(err)
	}
	replanCases := []struct {
		name string
		args string
	}{
		{"edit missing line", fmt.Sprintf(`{"draft_id":%q,"edits":[{"line":99,"qty":2}]}`, preOut.DraftID)},
		{"edit invalid qty", fmt.Sprintf(`{"draft_id":%q,"edits":[{"line":1,"qty":-5}]}`, preOut.DraftID)},
		{"edit invalid target", fmt.Sprintf(`{"draft_id":%q,"edits":[{"line":1,"target":"bad"}]}`, preOut.DraftID)},
	}
	for _, tc := range replanCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := callExt(t, h, "call", wire.MCPToolCallParams{
				Contribution: "household_import_preview",
				Args:         wire.MCPToolArguments(json.RawMessage(tc.args)),
			})
			if extCode(err) != "invalid_params" {
				t.Fatalf("%s: code = %q (%v), want invalid_params", tc.name, extCode(err), err)
			}
		})
	}
}

func TestExtHandlerTypedSaveAndStatusConflictErrorCodes(t *testing.T) {
	dir := t.TempDir()
	st := seeded(t, true)
	h := NewExtHandler(dir, st, imports.Open(dir), shanghai, nil)

	// Create a buy record and mark it bought so transitioning back to 待买 is a flow conflict.
	buyRes, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_save",
		Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"buy","title":"测试采购"}`)),
		RequestID:    "save-buy-1",
	})
	if err != nil {
		t.Fatalf("create buy: %v", err)
	}
	var buyOut struct {
		Record struct {
			ID string `json:"id"`
		} `json:"record"`
	}
	if err := json.Unmarshal([]byte(buyRes.(wire.MCPToolCallResult).Text), &buyOut); err != nil {
		t.Fatal(err)
	}
	if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
		Contribution: "household_purchase",
		Args:         wire.MCPToolArguments(json.RawMessage(fmt.Sprintf(`{"ids":[%q],"bought":true}`, buyOut.Record.ID))),
		RequestID:    "close-buy-1",
	}); err != nil {
		t.Fatalf("close buy: %v", err)
	}

	cases := []struct {
		name     string
		tool     string
		args     string
		wantCode string
	}{
		{"missing title", "household_save", `{"type":"place"}`, "invalid_params"},
		{"invalid type", "household_save", `{"type":"unknown","title":"x"}`, "invalid_params"},
		{"unknown property", "household_save", `{"type":"place","title":"x","values":{"nope":1}}`, "invalid_params"},
		{"change type on edit", "household_save", fmt.Sprintf(`{"id":%q,"type":"place"}`, buyOut.Record.ID), "invalid_params"},
		{"invalid stage name", "household_save", fmt.Sprintf(`{"id":%q,"status":"未知状态"}`, buyOut.Record.ID), "invalid_params"},
		{"already closed purchase", "household_purchase", fmt.Sprintf(`{"ids":[%q],"bought":true}`, buyOut.Record.ID), "conflict"},
		{"missing record", "household_save", `{"id":"e9999","title":"x"}`, "not_found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := callExt(t, h, "describe", wire.MCPToolCallParams{
				Contribution: wire.MCPToolName(tc.tool),
				Args:         wire.MCPToolArguments(json.RawMessage(tc.args)),
			}); extCode(err) != tc.wantCode {
				t.Fatalf("%s: code = %q (%v), want %q", tc.name, extCode(err), err, tc.wantCode)
			}
		})
	}
}

func TestReceiptStoreWriteFailureDoesNotMutateMemory(t *testing.T) {
	dir := t.TempDir()
	rs := openReceiptStore(dir)
	first := toolReceipt{
		RequestID:    "r-1",
		Contribution: "household_restock",
		ArgsHash:     "hash-1",
		ResultText:   `{"records":[]}`,
	}
	if err := rs.record(first); err != nil {
		t.Fatalf("record first: %v", err)
	}

	writeErr := errors.New("simulated disk full")
	rs.writeFile = func(string, []byte) error { return writeErr }

	// record failure must leave both memory and disk untouched.
	second := toolReceipt{
		RequestID:    "r-2",
		Contribution: "household_restock",
		ArgsHash:     "hash-2",
		ResultText:   `{"records":[]}`,
	}
	if err := rs.record(second); !errors.Is(err, writeErr) {
		t.Fatalf("record second err = %v, want %v", err, writeErr)
	}
	if _, found, err := rs.lookup("r-2"); err != nil || found {
		t.Fatalf("failed record mutated memory: found=%v err=%v", found, err)
	}
	if got, found, err := rs.lookup("r-1"); err != nil || !found || got.ArgsHash != first.ArgsHash {
		t.Fatalf("first entry damaged in memory: got=%+v found=%v err=%v", got, found, err)
	}

	// begin failure must also leave memory untouched.
	if err := rs.begin(second); !errors.Is(err, writeErr) {
		t.Fatalf("begin second err = %v, want %v", err, writeErr)
	}
	if _, found, err := rs.lookup("r-2"); err != nil || found {
		t.Fatalf("failed begin mutated memory: found=%v err=%v", found, err)
	}

	// Disk reload must match memory exactly.
	reloaded := openReceiptStore(dir)
	if len(reloaded.entries) != 1 || reloaded.entries[0].RequestID != "r-1" {
		t.Fatalf("reloaded entries = %+v, want only r-1", reloaded.entries)
	}
}

func TestExtHandlerReceiptPersistenceFailureAndRestartRecovery(t *testing.T) {
	t.Run("unwritable receipt path blocks write cleanly", func(t *testing.T) {
		dataDir := t.TempDir()
		// A regular file cannot contain mcp_receipts.json even when tests run as root.
		badReceiptDir := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(badReceiptDir, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		st := store.Open(dataDir)
		var changes atomic.Int32
		h := NewExtHandler(badReceiptDir, st, imports.Open(dataDir), shanghai, func() { changes.Add(1) })

		_, err := callExt(t, h, "do", wire.MCPToolDoParams{
			Contribution: "household_save",
			Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"place","title":"不应写入"}`)),
			RequestID:    "req-unwritable",
		})
		if extCode(err) != "failed" {
			t.Fatalf("unwritable receipt dir code = %q (%v), want failed", extCode(err), err)
		}
		if changes.Load() != 0 {
			t.Fatalf("failed pre-write receipt must not trigger changed(), got %d", changes.Load())
		}
		if len(h.receipts.entries) != 0 {
			t.Fatalf("failed receipt must not be cached in memory: entries=%+v", h.receipts.entries)
		}
		// Formal storage must remain untouched.
		listRes, err := callExt(t, h, "call", wire.MCPToolCallParams{
			Contribution: "household_list",
			Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"place"}`)),
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(listRes.(wire.MCPToolCallResult).Text, "不应写入") {
			t.Fatalf("formal store was mutated despite receipt load/begin failure: %s", listRes.(wire.MCPToolCallResult).Text)
		}
	})

	t.Run("simulated begin write failure leaves memory and storage untouched", func(t *testing.T) {
		dir := t.TempDir()
		var changes atomic.Int32
		h := NewExtHandler(dir, store.Open(dir), imports.Open(dir), shanghai, func() { changes.Add(1) })
		h.receipts.writeFile = func(string, []byte) error { return errors.New("simulated EACCES") }

		_, err := callExt(t, h, "do", wire.MCPToolDoParams{
			Contribution: "household_save",
			Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"place","title":"不应写入2"}`)),
			RequestID:    "req-begin-fail",
		})
		if extCode(err) != "failed" {
			t.Fatalf("begin failure code = %q (%v), want failed", extCode(err), err)
		}
		if changes.Load() != 0 {
			t.Fatalf("changed() = %d, want 0", changes.Load())
		}
		if _, found, lerr := h.receipts.lookup("req-begin-fail"); lerr != nil || found {
			t.Fatalf("failed begin must not cache receipt in memory: found=%v err=%v", found, lerr)
		}
		// Recover writeFile and retry with the same request_id: must execute cleanly.
		h.receipts.writeFile = nil
		if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
			Contribution: "household_save",
			Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"place","title":"恢复写入"}`)),
			RequestID:    "req-begin-fail",
		}); err != nil {
			t.Fatalf("retry after writeFile recovery: %v", err)
		}
		if changes.Load() != 1 {
			t.Fatalf("changed() after recovery = %d, want 1", changes.Load())
		}
	})

	t.Run("read-only receipt dir fails and recovers when writable", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("chmod 0500 does not block root writes")
		}
		dataDir := t.TempDir()
		receiptDir := t.TempDir()
		if err := os.Chmod(receiptDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(receiptDir, 0o700) })

		st := store.Open(dataDir)
		var changes atomic.Int32
		h := NewExtHandler(receiptDir, st, imports.Open(dataDir), shanghai, func() { changes.Add(1) })

		_, err := callExt(t, h, "do", wire.MCPToolDoParams{
			Contribution: "household_save",
			Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"place","title":"阳台"}`)),
			RequestID:    "req-ro-retry",
		})
		if extCode(err) != "failed" {
			t.Fatalf("read-only receipt dir code = %q (%v), want failed", extCode(err), err)
		}
		if changes.Load() != 0 {
			t.Fatalf("changed() = %d, want 0", changes.Load())
		}

		// Restore write permissions: the same request_id must now execute cleanly and survive restart.
		if err := os.Chmod(receiptDir, 0o700); err != nil {
			t.Fatal(err)
		}
		res, err := callExt(t, h, "do", wire.MCPToolDoParams{
			Contribution: "household_save",
			Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"place","title":"阳台"}`)),
			RequestID:    "req-ro-retry",
		})
		if err != nil {
			t.Fatalf("retry after chmod 0700: %v", err)
		}
		if changes.Load() != 1 {
			t.Fatalf("changed() after recovery = %d, want 1", changes.Load())
		}

		// Restart handler on the same directories: replay returns identical result without re-creating.
		var restartChanges atomic.Int32
		h2 := NewExtHandler(receiptDir, store.Open(dataDir), imports.Open(dataDir), shanghai, func() { restartChanges.Add(1) })
		replayed, err := callExt(t, h2, "do", wire.MCPToolDoParams{
			Contribution: "household_save",
			Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"place","title":"阳台"}`)),
			RequestID:    "req-ro-retry",
		})
		if err != nil {
			t.Fatalf("restart replay: %v", err)
		}
		if replayed.(wire.MCPToolCallResult).Text != res.(wire.MCPToolCallResult).Text {
			t.Fatalf("restart replay mismatch: got %s want %s", replayed.(wire.MCPToolCallResult).Text, res.(wire.MCPToolCallResult).Text)
		}
		if restartChanges.Load() != 0 {
			t.Fatalf("restart replay triggered changed(): %d", restartChanges.Load())
		}
	})

	t.Run("mid-flight commit failure keeps pending on disk and blocks duplicate after restart", func(t *testing.T) {
		dir := t.TempDir()
		st := store.Open(dir)
		imp := imports.Open(dir)
		h := NewExtHandler(dir, st, imp, shanghai, nil)

		createRes, err := callExt(t, h, "do", wire.MCPToolDoParams{
			Contribution: "household_save",
			Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"item","title":"酸奶","values":{"qty":10,"unit":"杯"}}`)),
			RequestID:    "req-init-yogurt",
		})
		if err != nil {
			t.Fatalf("create yogurt: %v", err)
		}
		var created struct {
			Record struct {
				ID string `json:"id"`
			} `json:"record"`
		}
		if err := json.Unmarshal([]byte(createRes.(wire.MCPToolCallResult).Text), &created); err != nil {
			t.Fatal(err)
		}

		// Allow Phase 1 (begin) to persist Pending=true, then fail Phase 2 (commit).
		writes := 0
		h.receipts.writeFile = func(path string, data []byte) error {
			writes++
			if writes == 2 {
				return errors.New("simulated commit fsync failure")
			}
			return writeFileAtomic(path, data)
		}

		useArgs := fmt.Sprintf(`{"id":%q,"amount":3}`, created.Record.ID)
		if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
			Contribution: "household_use",
			Args:         wire.MCPToolArguments(json.RawMessage(useArgs)),
			RequestID:    "req-use-midfail",
		}); extCode(err) != "failed" {
			t.Fatalf("commit failure code = %q (%v), want failed", extCode(err), err)
		}

		// Both memory and disk must hold the same Pending=true receipt (no split-brain).
		memRec, found, err := h.receipts.lookup("req-use-midfail")
		if err != nil || !found || !memRec.Pending {
			t.Fatalf("memory receipt = %+v found=%v err=%v, want Pending=true", memRec, found, err)
		}
		diskRec, found, err := openReceiptStore(dir).lookup("req-use-midfail")
		if err != nil || !found || !diskRec.Pending {
			t.Fatalf("disk receipt = %+v found=%v err=%v, want Pending=true", diskRec, found, err)
		}

		// Restore normal writes: retrying the same request_id in-process must refuse with conflict (no double-use).
		h.receipts.writeFile = nil
		if _, err := callExt(t, h, "do", wire.MCPToolDoParams{
			Contribution: "household_use",
			Args:         wire.MCPToolArguments(json.RawMessage(useArgs)),
			RequestID:    "req-use-midfail",
		}); extCode(err) != "conflict" {
			t.Fatalf("in-process retry of pending request_id code = %q (%v), want conflict", extCode(err), err)
		}

		// Simulate process restart: retrying the same request_id must still refuse with conflict and qty must stay 7.
		h2 := NewExtHandler(dir, store.Open(dir), imports.Open(dir), shanghai, nil)
		if _, err := callExt(t, h2, "do", wire.MCPToolDoParams{
			Contribution: "household_use",
			Args:         wire.MCPToolArguments(json.RawMessage(useArgs)),
			RequestID:    "req-use-midfail",
		}); extCode(err) != "conflict" {
			t.Fatalf("post-restart retry of pending request_id code = %q (%v), want conflict", extCode(err), err)
		}
		listRes, err := callExt(t, h2, "call", wire.MCPToolCallParams{
			Contribution: "household_list",
			Args:         wire.MCPToolArguments(json.RawMessage(`{"type":"item"}`)),
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(listRes.(wire.MCPToolCallResult).Text, `"qty":7`) {
			t.Fatalf("expected qty 7 (single execution, no double-use), got %s", listRes.(wire.MCPToolCallResult).Text)
		}

		// A fresh request_id after restart works normally and replays idempotently across another restart.
		freshRes, err := callExt(t, h2, "do", wire.MCPToolDoParams{
			Contribution: "household_use",
			Args:         wire.MCPToolArguments(json.RawMessage(fmt.Sprintf(`{"id":%q,"amount":2}`, created.Record.ID))),
			RequestID:    "req-use-fresh",
		})
		if err != nil {
			t.Fatalf("fresh request after restart: %v", err)
		}
		if !strings.Contains(freshRes.(wire.MCPToolCallResult).Text, `"qty":5`) {
			t.Fatalf("expected qty 5, got %s", freshRes.(wire.MCPToolCallResult).Text)
		}
		h3 := NewExtHandler(dir, store.Open(dir), imports.Open(dir), shanghai, nil)
		replayed, err := callExt(t, h3, "do", wire.MCPToolDoParams{
			Contribution: "household_use",
			Args:         wire.MCPToolArguments(json.RawMessage(fmt.Sprintf(`{"id":%q,"amount":2}`, created.Record.ID))),
			RequestID:    "req-use-fresh",
		})
		if err != nil || replayed.(wire.MCPToolCallResult).Text != freshRes.(wire.MCPToolCallResult).Text {
			t.Fatalf("second restart replay = %v, err = %v", replayed, err)
		}
	})
}

func TestExtHandlerMealSuggestLimitBounds(t *testing.T) {
	dir := t.TempDir()
	h := NewExtHandler(dir, seeded(t, true), imports.Open(dir), shanghai, nil)

	// Negative limits violate manifest minimum: 0 and must return invalid_params.
	for _, rawArgs := range []string{`{"limit":-1}`, `{"limit":-100}`} {
		if _, err := callExt(t, h, "call", wire.MCPToolCallParams{
			Contribution: "household_meal_suggest",
			Args:         wire.MCPToolArguments(json.RawMessage(rawArgs)),
		}); extCode(err) != "invalid_params" {
			t.Fatalf("household_meal_suggest(%s): code = %q (%v), want invalid_params", rawArgs, extCode(err), err)
		}
	}

	// Omitted and 0 return all ideas (3 in seeded samples); positive bounds cap the result.
	cases := []struct {
		args    string
		wantLen int
	}{
		{`{}`, 3},
		{`{"limit":0}`, 3},
		{`{"limit":1}`, 1},
		{`{"limit":2}`, 2},
		{`{"limit":10}`, 3},
	}
	for _, tc := range cases {
		res, err := callExt(t, h, "call", wire.MCPToolCallParams{
			Contribution: "household_meal_suggest",
			Args:         wire.MCPToolArguments(json.RawMessage(tc.args)),
		})
		if err != nil {
			t.Fatalf("household_meal_suggest(%s): %v", tc.args, err)
		}
		var out struct {
			Ideas []any `json:"ideas"`
		}
		if err := json.Unmarshal([]byte(res.(wire.MCPToolCallResult).Text), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Ideas) != tc.wantLen {
			t.Fatalf("household_meal_suggest(%s): got %d ideas, want %d", tc.args, len(out.Ideas), tc.wantLen)
		}
	}
}
