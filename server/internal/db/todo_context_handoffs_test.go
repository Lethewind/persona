package db

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"
)

// JSON's escapes for U+0000 (either case), and an escaped backslash followed by u0000: the text, not a NUL.
const (
	nulEsc        = `\` + "u0000"
	nulEscUpper   = `\` + "U0000"
	literalNulEsc = `\\` + "u0000"
)

func TestTodoContextHandoffsCRUDIdempotencyAndCascade(t *testing.T) {
	d := open(t)
	ctx := context.Background()

	if _, err := d.pool.Exec(ctx, `INSERT INTO todos (id, title) VALUES ('todo_h1', 'Continue on codex')`); err != nil {
		t.Fatal(err)
	}

	t1 := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	first, created, err := d.CreateTodoContextHandoff(ctx, TodoContextHandoffRow{
		ID:             "handoff_1",
		OperationID:    "op_1",
		TodoID:         "todo_h1",
		SourceMachine:  "box",
		SourceSession:  "sess_old",
		SourceLauncher: "claude",
		SourceAgent:    "claude",
		TargetMachine:  "box",
		TargetLauncher: "codex",
		TargetAgent:    "codex",
		SourceRanges:   json.RawMessage(`[{"machine_id":"box","session_id":"sess_old","from_seq":1,"to_seq":5,"item_count":5}]`),
		BriefRevision:  "brief_1@2026-11-23T09:00:00Z",
		DiffRef:        json.RawMessage(`{"scope":"uncommitted","base_short":"abc1234"}`),
		Strategy:       "fresh_full_summary",
		Generator:      "deterministic_v1",
		Summary:        "saved summary v1",
		MissingSources: json.RawMessage(`[]`),
		DeliveryStatus: "pending",
		CreatedAt:      t1,
		UpdatedAt:      t1,
	})
	if err != nil {
		t.Fatalf("CreateTodoContextHandoff first: %v", err)
	}
	if !created || first == nil || first.ID != "handoff_1" || first.DeliveryStatus != "pending" {
		t.Fatalf("unexpected first create result: created=%v row=%+v", created, first)
	}
	if string(first.Metadata) != "{}" {
		t.Fatalf("a legacy handoff should have empty metadata: %s", first.Metadata)
	}

	// Duplicate (todo_id, operation_id) must stay idempotent and return the original row.
	dup, created, err := d.CreateTodoContextHandoff(ctx, TodoContextHandoffRow{
		ID:             "handoff_dup",
		OperationID:    "op_1",
		TodoID:         "todo_h1",
		Summary:        "should not overwrite",
		DeliveryStatus: "pending",
		CreatedAt:      t1.Add(time.Minute),
		UpdatedAt:      t1.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("CreateTodoContextHandoff duplicate: %v", err)
	}
	if created || dup == nil || dup.ID != "handoff_1" || dup.Summary != "saved summary v1" {
		t.Fatalf("duplicate op did not return original row: created=%v row=%+v", created, dup)
	}

	deliveredAt := t1.Add(2 * time.Minute)
	updated, err := d.UpdateTodoContextHandoffDelivery(ctx, "handoff_1", "box", "sess_new", "codex", "accepted", "", deliveredAt)
	if err != nil {
		t.Fatalf("UpdateTodoContextHandoffDelivery: %v", err)
	}
	if updated == nil || updated.DeliveryStatus != "accepted" || updated.TargetSession != "sess_new" || updated.DeliveredAt == nil {
		t.Fatalf("delivery update mismatch: %+v", updated)
	}

	// Superseding regeneration creates a second row while preserving the first.
	t2 := t1.Add(5 * time.Minute)
	second, created, err := d.CreateTodoContextHandoff(ctx, TodoContextHandoffRow{
		ID:             "handoff_2",
		OperationID:    "op_2",
		TodoID:         "todo_h1",
		SourceMachine:  "box",
		SourceSession:  "sess_new",
		SourceLauncher: "codex",
		TargetMachine:  "box",
		TargetLauncher: "profiles-ag",
		SupersedesID:   "handoff_1",
		Summary:        "saved summary v2",
		DeliveryStatus: "rejected",
		DeliveryError:  "launcher missing",
		Metadata:       json.RawMessage(`{"target_tier":"review","budget":{"limit_tokens":16000}}`),
		CreatedAt:      t2,
		UpdatedAt:      t2,
	})
	if err != nil || !created || second == nil {
		t.Fatalf("CreateTodoContextHandoff second: created=%v row=%+v err=%v", created, second, err)
	}

	list, err := d.ListTodoContextHandoffs(ctx, "todo_h1")
	if err != nil {
		t.Fatalf("ListTodoContextHandoffs: %v", err)
	}
	if len(list) != 2 || list[0].ID != "handoff_2" || list[0].SupersedesID != "handoff_1" || list[1].ID != "handoff_1" {
		t.Fatalf("list ordering/preservation mismatch: %+v", list)
	}
	var metadata struct {
		TargetTier string `json:"target_tier"`
		Budget     struct {
			LimitTokens int `json:"limit_tokens"`
		} `json:"budget"`
	}
	if err := json.Unmarshal(list[0].Metadata, &metadata); err != nil || metadata.TargetTier != "review" || metadata.Budget.LimitTokens != 16000 {
		t.Fatalf("compact metadata did not round-trip: %s (%v)", list[0].Metadata, err)
	}

	byOp, err := d.GetTodoContextHandoffByOperation(ctx, "todo_h1", "op_1")
	if err != nil || byOp == nil || byOp.ID != "handoff_1" {
		t.Fatalf("GetTodoContextHandoffByOperation mismatch: row=%+v err=%v", byOp, err)
	}

	// Cascade delete removes handoffs when the parent to-do is deleted.
	if _, err := d.pool.Exec(ctx, `DELETE FROM todos WHERE id = 'todo_h1'`); err != nil {
		t.Fatal(err)
	}
	afterDelete, err := d.ListTodoContextHandoffs(ctx, "todo_h1")
	if err != nil || len(afterDelete) != 0 {
		t.Fatalf("expected cascade delete to clear handoffs, got len=%d err=%v", len(afterDelete), err)
	}
}

// A continuation's snapshot or delivery error can carry NUL (U+0000): TEXT refuses it (SQLSTATE 22021) and JSONB
// refuses it raw or escaped (22P05), which failed the whole continuation (#34869). The write boundary strips it.
func TestSanitizeTodoContextHandoffRowStripsNUL(t *testing.T) {
	got, err := sanitizeTodoContextHandoffRow(TodoContextHandoffRow{
		ID:             "handoff_nul",
		OperationID:    "op_nul",
		TodoID:         "todo_nul",
		SourceMachine:  "box\x00",
		SourceSession:  "sess\x00old",
		SourceLauncher: "claude\x00",
		SourceAgent:    "\x00claude",
		TargetMachine:  "box\x002",
		TargetSession:  "sess\x00new",
		TargetLauncher: "codex\x00",
		TargetAgent:    "co\x00dex",
		BriefRevision:  "brief\x00_1",
		Strategy:       "fresh_full\x00_summary",
		Generator:      "deterministic\x00_v1",
		Summary:        "env: PATH=/usr/bin\x00HOME=/root\x00\n第二行",
		DeliveryStatus: "rejected\x00",
		DeliveryError:  "launcher\x00 missing",
		SourceRanges:   json.RawMessage(`[{"session_id":"sess` + nulEsc + `old","note":"a` + nulEscUpper + `b"}]`),
		DiffRef:        json.RawMessage("{\"scope\":\"uncommitted\x00\",\"literal\":\"" + literalNulEsc + "\"}"),
		MissingSources: json.RawMessage(`["gone` + nulEsc + `"]`),
		Metadata:       json.RawMessage(`{"target_tier":"review` + nulEsc + `","odd":"\\` + nulEsc + `x"}`),
	})
	if err != nil {
		t.Fatalf("sanitizeTodoContextHandoffRow: %v", err)
	}
	want := TodoContextHandoffRow{
		ID: "handoff_nul", OperationID: "op_nul", TodoID: "todo_nul",
		SourceMachine: "box", SourceSession: "sessold", SourceLauncher: "claude", SourceAgent: "claude",
		TargetMachine: "box2", TargetSession: "sessnew", TargetLauncher: "codex", TargetAgent: "codex",
		BriefRevision: "brief_1", Strategy: "fresh_full_summary", Generator: "deterministic_v1",
		Summary: "env: PATH=/usr/binHOME=/root\n第二行", DeliveryStatus: "rejected", DeliveryError: "launcher missing",
	}
	text := got
	text.SourceRanges, text.DiffRef, text.MissingSources, text.Metadata = nil, nil, nil, nil
	if !reflect.DeepEqual(text, want) {
		t.Fatalf("text columns:\n got %+v\nwant %+v", text, want)
	}
	for name, c := range map[string]struct{ got, want string }{
		"source_ranges":   {string(got.SourceRanges), `[{"session_id":"sessold","note":"ab"}]`},
		"diff_ref":        {string(got.DiffRef), `{"scope":"uncommitted","literal":"` + literalNulEsc + `"}`},
		"missing_sources": {string(got.MissingSources), `["gone"]`},
		"metadata":        {string(got.Metadata), `{"target_tier":"review","odd":"\\x"}`},
	} {
		if c.got != c.want {
			t.Errorf("%s = %s, want %s", name, c.got, c.want)
		}
		if !json.Valid([]byte(c.got)) {
			t.Errorf("%s is no longer valid JSON: %s", name, c.got)
		}
	}

	// A NUL in a JSON object key is refused rather than rewritten: stripping it could merge two keys.
	if _, err := sanitizeTodoContextHandoffRow(TodoContextHandoffRow{Metadata: json.RawMessage(`{"a` + nulEsc + `b":1}`)}); !errors.Is(err, ErrSettingJSONBNULKey) {
		t.Fatalf("NUL object key: err = %v, want ErrSettingJSONBNULKey", err)
	}
}

func TestTodoContextHandoffsStoreTextAndJSONBWithNUL(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	if _, err := d.pool.Exec(ctx, `INSERT INTO todos (id, title) VALUES ('todo_nul', 'Continue with NUL output')`); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	row, created, err := d.CreateTodoContextHandoff(ctx, TodoContextHandoffRow{
		ID:             "handoff_nul",
		OperationID:    "op_nul",
		TodoID:         "todo_nul",
		SourceMachine:  "box",
		SourceSession:  "sess\x00old",
		TargetLauncher: "codex\x00",
		Strategy:       "fresh_full_summary",
		Generator:      "deterministic_v1",
		Summary:        "printf output: a\x00b",
		SourceRanges:   json.RawMessage(`[{"session_id":"sess` + nulEsc + `old"}]`),
		DiffRef:        json.RawMessage(`{"scope":"uncommitted` + nulEscUpper + `","literal":"` + literalNulEsc + `"}`),
		MissingSources: json.RawMessage("[\"gone\x00\"]"),
		Metadata:       json.RawMessage(`{"target_tier":"review` + nulEsc + `"}`),
		CreatedAt:      at,
	})
	if err != nil || !created || row == nil {
		t.Fatalf("CreateTodoContextHandoff with NUL: created=%v row=%+v err=%v", created, row, err)
	}
	if row.Summary != "printf output: ab" || row.SourceSession != "sessold" || row.TargetLauncher != "codex" {
		t.Fatalf("text columns kept or lost more than NUL: %+v", row)
	}
	var diff struct{ Scope, Literal string }
	if err := json.Unmarshal(row.DiffRef, &diff); err != nil || diff.Scope != "uncommitted" || diff.Literal != nulEsc {
		t.Fatalf("diff_ref = %s (%v)", row.DiffRef, err)
	}
	var ranges []struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(row.SourceRanges, &ranges); err != nil || len(ranges) != 1 || ranges[0].SessionID != "sessold" {
		t.Fatalf("source_ranges = %s (%v)", row.SourceRanges, err)
	}
	var meta struct {
		TargetTier string `json:"target_tier"`
	}
	if err := json.Unmarshal(row.Metadata, &meta); err != nil || meta.TargetTier != "review" {
		t.Fatalf("metadata = %s (%v)", row.Metadata, err)
	}

	updated, err := d.UpdateTodoContextHandoffDelivery(ctx, "handoff_nul", "box\x00", "sess\x00new", "co\x00dex", "rejected\x00", "start failed: a\x00b", at.Add(time.Minute))
	if err != nil || updated == nil {
		t.Fatalf("UpdateTodoContextHandoffDelivery with NUL: row=%+v err=%v", updated, err)
	}
	if updated.TargetMachine != "box" || updated.TargetSession != "sessnew" || updated.TargetAgent != "codex" ||
		updated.DeliveryStatus != "rejected" || updated.DeliveryError != "start failed: ab" {
		t.Fatalf("delivery update kept or lost more than NUL: %+v", updated)
	}
}
