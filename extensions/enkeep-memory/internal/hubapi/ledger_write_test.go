package hubapi

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestRulebooksListRPC(t *testing.T) {
	ctx := context.Background()

	// Nil Call gracefully waits for hub I6.
	h := &HTTP{}
	if _, err := h.Rulebooks(ctx); !errors.Is(err, ErrWaitingHub) {
		t.Fatalf("nil Call: got %v, want ErrWaitingHub", err)
	}

	// Happy path decodes rulebook configs.
	h.Call = func(_ context.Context, method string, _ any, out any) error {
		if method != RulebooksListMethod {
			t.Fatalf("method = %q, want %q", method, RulebooksListMethod)
		}
		return json.Unmarshal([]byte(`{"rulebooks":[{"slug":"demo-handbook","title":"Demo Handbook","groups":["ops","release"],"max_lines":150,"max_bytes":16384,"audience":{"roles":["leader"],"inject_snapshot":true},"writers":{"roles":["main"],"app_ui":true},"materialize":{"enabled":true,"target_slug":"demo-handbook"}}]}`), out)
	}
	rbs, err := h.Rulebooks(ctx)
	if err != nil || len(rbs) != 1 || rbs[0].Slug != "demo-handbook" || rbs[0].MaxLines != 150 || !rbs[0].Materialize.Enabled {
		t.Fatalf("Rulebooks = %+v, err = %v", rbs, err)
	}

	// Unknown method maps to ErrWaitingHub.
	h.Call = func(context.Context, string, any, any) error {
		return &ext.Error{Code: "unknown_method", Message: "not implemented"}
	}
	if _, err := h.Rulebooks(ctx); !errors.Is(err, ErrWaitingHub) {
		t.Fatalf("unknown_method: got %v, want ErrWaitingHub", err)
	}

	// Permission denied maps to both *LedgerDenied and ErrNoScope.
	h.Call = func(context.Context, string, any, any) error {
		return &ext.Error{Code: "permission_denied", Message: "denied", Data: json.RawMessage(`{"scope":"assistant.entries.read"}`)}
	}
	_, err = h.Rulebooks(ctx)
	var denied *LedgerDenied
	if !errors.Is(err, ErrNoScope) || !errors.As(err, &denied) || denied.Scope != LedgerScope {
		t.Fatalf("permission_denied: got %v, want ErrNoScope + LedgerDenied(%s)", err, LedgerScope)
	}
}

func TestLedgerWriteAndWithdrawRPC(t *testing.T) {
	ctx := context.Background()

	// Narrow scope enforcement rejects non-rule or missing rulebook before calling RPC.
	called := false
	h := &HTTP{Call: func(context.Context, string, any, any) error {
		called = true
		return nil
	}}
	for _, bad := range []LedgerWriteRequest{
		{Entry: LedgerEntry{Type: "fact", Text: "not a rule", Rule: &LedgerRule{Rulebook: "demo-handbook"}}},
		{Entry: LedgerEntry{Type: "rule", Text: "missing rule struct"}},
		{Entry: LedgerEntry{Type: "rule", Text: "empty rulebook", Rule: &LedgerRule{Rulebook: "   "}}},
	} {
		if _, err := h.WriteEntry(ctx, bad); !errors.Is(err, ErrNarrowWriteScope) {
			t.Fatalf("WriteEntry(%+v): got %v, want ErrNarrowWriteScope", bad, err)
		}
	}
	for _, badW := range []LedgerWithdrawRequest{
		{ID: "e1", Status: "superseded", Reason: "obsolete"},
		{ID: "e1", Status: "superseded", Reason: "obsolete", TargetEntry: &LedgerEntry{ID: "e1", Type: "decision", Tags: []string{"rulebook:demo-handbook"}}},
		{ID: "e1", Status: "superseded", Reason: "obsolete", TargetEntry: &LedgerEntry{ID: "e1", Type: "rule", Tags: []string{"personal"}}},
		{ID: "e1", Status: "superseded", Reason: "obsolete", Rulebook: "demo-handbook", TargetEntry: &LedgerEntry{ID: "e1", Type: "rule", Tags: []string{"rulebook:other-book"}}},
		{ID: "e1", Status: "active", Reason: "invalid status", Rulebook: "demo-handbook"},
	} {
		if _, err := h.WithdrawEntry(ctx, badW); err == nil {
			t.Fatalf("WithdrawEntry(%+v): expected error, got nil", badW)
		}
	}
	if called {
		t.Fatal("RPC must not be called when client-side narrow scope validation rejects")
	}

	// Happy path WriteEntry mirrors rulebook tag and forwards expected_head_id + idempotency_key.
	var gotParams map[string]any
	h.Call = func(_ context.Context, method string, params, out any) error {
		if method != LedgerWriteMethod {
			t.Fatalf("method = %q, want %q", method, LedgerWriteMethod)
		}
		b, _ := json.Marshal(params)
		if err := wire.ValidateParams(LedgerWriteMethod, b); err != nil {
			t.Fatalf("assistant.entries.write params fail wire schema: %v\n%s", err, b)
		}
		_ = json.Unmarshal(b, &gotParams)
		return json.Unmarshal([]byte(`{"entry":{"id":"r2","type":"rule","text":"Require two reviews.","status":"active","rule":{"rulebook":"demo-handbook","key":"ops.review","group":"ops"}},"head_id":"r2"}`), out)
	}
	wres, err := h.WriteEntry(ctx, LedgerWriteRequest{
		Entry: LedgerEntry{
			Type:       "rule",
			Text:       "Require two reviews.",
			Supersedes: "r1",
			Rule:       &LedgerRule{Rulebook: "demo-handbook", Key: "ops.review", Group: "ops", Priority: 80},
		},
		ExpectedHeadID: "r1",
		IdempotencyKey: "idem-001",
		ReplaceIDs:     []string{"r1-dup"},
	})
	if err != nil || wres.ID != "r2" || wres.HeadID != "r2" {
		t.Fatalf("WriteEntry = %+v, err = %v", wres, err)
	}
	if gotParams["expected_head_id"] != "r1" || gotParams["idempotency_key"] != "idem-001" {
		t.Fatalf("forwarded params = %+v", gotParams)
	}
	entryMap := gotParams["entry"].(map[string]any)
	rawTags := entryMap["tag"].([]any)
	var tags []string
	for _, tg := range rawTags {
		tags = append(tags, tg.(string))
	}
	if !slices.Contains(tags, "rulebook:demo-handbook") {
		t.Fatalf("expected mirrored rulebook tag, got %v", tags)
	}

	// 409 Conflict decodes current_head_id and existing_id cleanly.
	h.Call = func(context.Context, string, any, any) error {
		return &ext.Error{
			Code:    "conflict",
			Message: "entry already superseded",
			Data:    json.RawMessage(`{"current_head_id":"r9","existing_id":"r8"}`),
		}
	}
	_, err = h.WriteEntry(ctx, LedgerWriteRequest{
		Entry: LedgerEntry{
			Type: "rule",
			Text: "Updated rule",
			Rule: &LedgerRule{Rulebook: "demo-handbook", Key: "ops.review", Group: "ops"},
		},
		ExpectedHeadID: "r1",
	})
	var ce *ConflictError
	if !errors.Is(err, ErrConflict) || !errors.As(err, &ce) || ce.CurrentHeadID != "r9" || ce.ExistingID != "r8" {
		t.Fatalf("conflict err = %v, want ConflictError(current_head_id=r9, existing_id=r8)", err)
	}

	// Permission denied on write with {scope} returns ErrNoScope with assistant.entries.write scope.
	h.Call = func(context.Context, string, any, any) error {
		return &ext.Error{
			Code:    "permission_denied",
			Message: "write scope not granted",
			Data:    json.RawMessage(`{"scope":"assistant.entries.write"}`),
		}
	}
	_, err = h.WriteEntry(ctx, LedgerWriteRequest{
		Entry: LedgerEntry{
			Type: "rule",
			Text: "Updated rule",
			Rule: &LedgerRule{Rulebook: "demo-handbook", Key: "ops.review", Group: "ops"},
		},
	})
	var denied *LedgerDenied
	if !errors.Is(err, ErrNoScope) || !errors.As(err, &denied) || denied.Scope != LedgerWriteScope {
		t.Fatalf("denied write err = %v, want LedgerDenied(%s)", err, LedgerWriteScope)
	}

	// Permission denied without {scope} data (e.g. caller role not in rulebook writers.roles)
	// preserves the hub message instead of misreporting a missing extension grant.
	h.Call = func(context.Context, string, any, any) error {
		return &ext.Error{
			Code:    "permission_denied",
			Message: "assistant.entries.write: rulebook demo-handbook takes this write only from the owner on the app screen or a conversation of its writer roles",
		}
	}
	_, err = h.WriteEntry(ctx, LedgerWriteRequest{
		Entry: LedgerEntry{
			Type: "rule",
			Text: "Updated rule",
			Rule: &LedgerRule{Rulebook: "demo-handbook", Key: "ops.review", Group: "ops"},
		},
		CallerSession: "side-session",
	})
	if err == nil || errors.Is(err, ErrNoScope) || !strings.Contains(err.Error(), "writer roles") {
		t.Fatalf("writer-role denial err = %v, want hub message without ErrNoScope", err)
	}

	// Happy path WithdrawEntry does not leak client-only guard fields on the wire.
	var withdrawWire map[string]any
	h.Call = func(_ context.Context, method string, params, out any) error {
		if method != LedgerWithdrawMethod {
			t.Fatalf("method = %q, want %q", method, LedgerWithdrawMethod)
		}
		b, _ := json.Marshal(params)
		if err := wire.ValidateParams(LedgerWithdrawMethod, b); err != nil {
			t.Fatalf("assistant.entries.withdraw params fail wire schema: %v\n%s", err, b)
		}
		_ = json.Unmarshal(b, &withdrawWire)
		return json.Unmarshal([]byte(`{"entry":{"id":"r3","type":"rule","status":"superseded","supersedes":"r2"},"id":"r3"}`), out)
	}
	target := &LedgerEntry{ID: "r2", Type: "rule", Tags: []string{"rulebook:demo-handbook"}}
	wdRes, err := h.WithdrawEntry(ctx, LedgerWithdrawRequest{
		ID:             "r2",
		Status:         "superseded",
		Reason:         "policy retired",
		ExpectedHeadID: "r2",
		IdempotencyKey: "idem-wd-1",
		Rulebook:       "demo-handbook",
		TargetEntry:    target,
	})
	if err != nil || wdRes.ID != "r3" {
		t.Fatalf("WithdrawEntry = %+v, err = %v", wdRes, err)
	}
	if _, leaked := withdrawWire["rulebook"]; leaked {
		t.Fatalf("client-only rulebook guard leaked on wire: %+v", withdrawWire)
	}
	if withdrawWire["expected_head_id"] != "r2" || withdrawWire["idempotency_key"] != "idem-wd-1" {
		t.Fatalf("withdraw wire = %+v", withdrawWire)
	}
}

func TestLedgerRawPreservesHistoryAndDropsProbes(t *testing.T) {
	ctx := context.Background()
	exp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h := &HTTP{Call: func(_ context.Context, method string, params, out any) error {
		if method != LedgerMethod {
			t.Fatalf("method = %q", method)
		}
		p := params.(map[string]any)
		if p["type"] != "rule" || p["tag"] != "rulebook:demo-handbook" || p["status"] != "all" {
			t.Fatalf("unexpected query params: %+v", p)
		}
		resp := struct {
			Entries []LedgerEntry `json:"entries"`
			After   string        `json:"after"`
			HasMore bool          `json:"has_more"`
		}{
			Entries: []LedgerEntry{
				{ID: "r1", Type: "rule", Text: "v1", Status: "active", Tags: []string{"rulebook:demo-handbook"}},
				{ID: "r2", Type: "rule", Text: "v2", Status: "active", Supersedes: "r1", Tags: []string{"rulebook:demo-handbook"}},
				{ID: "r3", Type: "rule", Text: "expired rule", Status: "expired", ExpiresAt: &exp, Tags: []string{"rulebook:demo-handbook"}},
				{ID: "r4", Type: "rule", Text: "wrong rule", Status: "wrong", Tags: []string{"rulebook:demo-handbook"}},
				{ID: "r5", Type: "rule", Text: "probe rule", Status: "active", Tags: []string{"rulebook:demo-handbook", "probe"}},
			},
		}
		b, _ := json.Marshal(resp)
		return json.Unmarshal(b, out)
	}}

	es, err := h.LedgerRaw(ctx, LedgerQuery{Type: "rule", Tag: "rulebook:demo-handbook", Status: "all"})
	if err != nil {
		t.Fatalf("LedgerRaw: %v", err)
	}
	if len(es) != 4 {
		t.Fatalf("got %d entries, want 4 (probe dropped, expired/wrong preserved): %+v", len(es), es)
	}
	if !es[0].Superseded() || es[1].Superseded() {
		t.Fatalf("supersede marking: r1=%v r2=%v", es[0].Superseded(), es[1].Superseded())
	}
}
