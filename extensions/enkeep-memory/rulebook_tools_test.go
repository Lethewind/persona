package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/rulebook"
)

type fakeRulebookHub struct {
	mu              sync.Mutex
	configs         []hubapi.RulebookConfig
	entries         []hubapi.LedgerEntry
	nextID          int
	listCalls       int
	writeCalls      int
	withdrawCall    int
	lastWriteReq    hubapi.LedgerWriteRequest
	lastWithdrawReq hubapi.LedgerWithdrawRequest
	rbErr           error
	writeErr        error
}

func newFakeRulebookHub() *fakeRulebookHub {
	return &fakeRulebookHub{
		configs: []hubapi.RulebookConfig{{
			Slug:     "demo-handbook",
			Title:    "Demo Handbook",
			Groups:   []string{"ops", "release"},
			MaxLines: 150,
			MaxBytes: 16384,
		}},
		nextID: 1,
	}
}

func (f *fakeRulebookHub) Rulebooks(context.Context) ([]hubapi.RulebookConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rbErr != nil {
		return nil, f.rbErr
	}
	return slices.Clone(f.configs), nil
}

func (f *fakeRulebookHub) LedgerRaw(_ context.Context, q hubapi.LedgerQuery) ([]hubapi.LedgerEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCalls++
	succStatus := map[string]string{}
	for _, e := range f.entries {
		if e.Supersedes != "" {
			if e.Status == "wrong" {
				succStatus[e.Supersedes] = "wrong"
			} else if succStatus[e.Supersedes] == "" {
				succStatus[e.Supersedes] = "superseded"
			}
		}
	}
	var out []hubapi.LedgerEntry
	for _, e := range f.entries {
		if q.Type != "" && e.Type != q.Type {
			continue
		}
		if q.Tag != "" && !slices.Contains(e.Tags, q.Tag) {
			continue
		}
		cp := e
		if st := succStatus[cp.ID]; st != "" {
			cp.Status = st
		}
		if q.Status == "active" && cp.Status != "active" {
			continue
		}
		out = append(out, cp)
	}
	return out, nil
}

func (f *fakeRulebookHub) WriteEntry(_ context.Context, req hubapi.LedgerWriteRequest) (hubapi.LedgerWriteResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writeCalls++
	f.lastWriteReq = req
	if f.writeErr != nil {
		return hubapi.LedgerWriteResult{}, f.writeErr
	}
	e := req.Entry
	e.ID = fmt.Sprintf("rb-%d", f.nextID)
	f.nextID++
	if e.Status == "" {
		e.Status = "active"
	}
	if e.At.IsZero() {
		e.At = time.Date(2026, 12, 1, 10, 0, f.nextID, 0, time.UTC)
	}
	f.entries = append(f.entries, e)
	return hubapi.LedgerWriteResult{Entry: e, ID: e.ID, HeadID: e.ID}, nil
}

func (f *fakeRulebookHub) WithdrawEntry(_ context.Context, req hubapi.LedgerWithdrawRequest) (hubapi.LedgerWithdrawResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.withdrawCall++
	f.lastWithdrawReq = req
	term := hubapi.LedgerEntry{
		ID:         fmt.Sprintf("rbw-%d", f.nextID),
		Type:       "rule",
		Supersedes: req.ID,
		Status:     req.Status,
		Tags:       []string{"rulebook:" + req.Rulebook},
		At:         time.Date(2026, 12, 1, 11, 0, f.nextID, 0, time.UTC),
	}
	f.nextID++
	f.entries = append(f.entries, term)
	return hubapi.LedgerWithdrawResult{Entry: term, ID: term.ID, HeadID: term.ID}, nil
}

func TestRulebookMCPToolsDescribeDoOnceAndCacheInvalidation(t *testing.T) {
	a, _ := toolApp(t)
	fh := newFakeRulebookHub()
	a.rb = rulebook.NewService(fh, nil, time.UTC)

	raw := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

	// 1. actions.describe produces clear bilingual summary for upsert and retire, and blocks secrets pre-card.
	out, err := a.connector(t.Context(), "actions.describe", raw(map[string]any{
		"contribution": connectorID,
		"name":         "enkeep_rule_upsert",
		"args": map[string]any{
			"rulebook": "demo-handbook",
			"group":    "ops",
			"key":      "ops.smoke",
			"text":     "Run smoke checks before production cutover.",
			"priority": 85,
		},
	}))
	if err != nil {
		t.Fatalf("describe upsert: %v", err)
	}
	summary := out.(map[string]any)["summary"].(string)
	if !strings.HasPrefix(summary, "enkeep 记忆：") || !strings.Contains(summary, "demo-handbook") || !strings.Contains(summary, "ops.smoke") {
		t.Fatalf("unexpected upsert describe summary: %q", summary)
	}

	// Secret must be rejected at describe time before presenting any card.
	if _, err := a.connector(t.Context(), "actions.describe", raw(map[string]any{
		"contribution": connectorID,
		"name":         "enkeep_rule_upsert",
		"args": map[string]any{
			"rulebook": "demo-handbook",
			"group":    "ops",
			"text":     "Use token " + "sk-ant-" + strings.Repeat("x", 32) + " for staging.",
		},
	})); err == nil {
		t.Fatal("describe upsert accepted a credential")
	}

	// Retire describe summary.
	out, err = a.connector(t.Context(), "actions.describe", raw(map[string]any{
		"contribution": connectorID,
		"name":         "enkeep_rule_retire",
		"args": map[string]any{
			"rulebook": "demo-handbook",
			"keys":     []string{"ops.smoke"},
			"reason":   "superseded by automated checks",
		},
	}))
	if err != nil {
		t.Fatalf("describe retire: %v", err)
	}
	if s := out.(map[string]any)["summary"].(string); !strings.HasPrefix(s, "enkeep 记忆：") || !strings.Contains(s, "ops.smoke") {
		t.Fatalf("unexpected retire describe summary: %q", s)
	}

	// 2. actions.do with repeated request_id executes write exactly once (doOnce).
	reqPayload := raw(map[string]any{
		"contribution":   connectorID,
		"name":           "enkeep_rule_upsert",
		"request_id":     "req-rule-1",
		"caller_session": "main",
		"args": map[string]any{
			"rulebook": "demo-handbook",
			"group":    "ops",
			"key":      "ops.smoke",
			"text":     "Run smoke checks before production cutover.",
			"priority": 85,
			"skip_llm": true,
		},
	})
	first, err := a.connector(t.Context(), "actions.do", reqPayload)
	if err != nil {
		t.Fatalf("actions.do upsert 1: %v", err)
	}
	second, err := a.connector(t.Context(), "actions.do", reqPayload)
	if err != nil {
		t.Fatalf("actions.do upsert 2: %v", err)
	}
	if first.(map[string]any)["text"] != second.(map[string]any)["text"] || fh.writeCalls != 1 {
		t.Fatalf("doOnce failed: first=%v second=%v writes=%d", first, second, fh.writeCalls)
	}

	// 3. Read tools: enkeep_rule_list (populates cache) and enkeep_rulebook_render.
	listText, err := call(t, a, "enkeep_rule_list", map[string]any{"rulebook": "demo-handbook"})
	if err != nil || !strings.Contains(listText, "ops.smoke") || !strings.Contains(listText, "active=1") {
		t.Fatalf("enkeep_rule_list: %q %v", listText, err)
	}
	callsAfterFirstList := fh.listCalls

	// Second read hits short cache without re-querying hub.
	if _, err := call(t, a, "enkeep_rule_list", map[string]any{"rulebook": "demo-handbook"}); err != nil {
		t.Fatalf("cached list: %v", err)
	}
	if fh.listCalls != callsAfterFirstList {
		t.Fatalf("expected cache hit: listCalls=%d, want %d", fh.listCalls, callsAfterFirstList)
	}

	// 4. event.assistant.entries.changed immediately invalidates the in-memory rulebook cache.
	fh.mu.Lock()
	fh.entries = append(fh.entries, hubapi.LedgerEntry{
		ID:     "rb-ext",
		Type:   "rule",
		Text:   "External rule added from another client.",
		Status: "active",
		At:     time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
		Tags:   []string{"rulebook:demo-handbook"},
		Rule:   &hubapi.LedgerRule{Rulebook: "demo-handbook", Key: "release.note", Group: "release", Priority: 60},
	})
	fh.mu.Unlock()

	if _, err := a.event(t.Context(), hubapi.LedgerChanged, raw(map[string]any{"id": "rb-ext", "record_id": "rb-ext", "status": "active", "rulebook": "demo-handbook"})); err != nil {
		t.Fatalf("event assistant.entries.changed: %v", err)
	}
	listAfterEv, err := call(t, a, "enkeep_rule_list", map[string]any{"rulebook": "demo-handbook"})
	if err != nil || !strings.Contains(listAfterEv, "active=2") || !strings.Contains(listAfterEv, "release.note") {
		t.Fatalf("list after event invalidation: %q %v", listAfterEv, err)
	}
	if fh.listCalls != callsAfterFirstList+1 {
		t.Fatalf("expected hub re-fetch after event: listCalls=%d, want %d", fh.listCalls, callsAfterFirstList+1)
	}

	// 5. Render tool returns deterministic Markdown & SHA-256 summary.
	renderText, err := call(t, a, "enkeep_rulebook_render", map[string]any{"rulebook": "demo-handbook", "format": "markdown"})
	if err != nil || !strings.Contains(renderText, "## ops") || !strings.Contains(renderText, "## release") || !strings.Contains(renderText, "sha256=") {
		t.Fatalf("enkeep_rulebook_render: %q %v", renderText, err)
	}

	// 6. Retire tool archives rule and invalidates cache.
	retText, err := call(t, a, "enkeep_rule_retire", map[string]any{
		"rulebook": "demo-handbook",
		"keys":     []string{"ops.smoke"},
		"reason":   "policy superseded",
	})
	if err != nil || !strings.Contains(retText, "marked 1 rule(s) superseded") {
		t.Fatalf("enkeep_rule_retire: %q %v", retText, err)
	}
	listFinal, err := call(t, a, "enkeep_rule_list", map[string]any{"rulebook": "demo-handbook"})
	if err != nil || !strings.Contains(listFinal, "active=1") {
		t.Fatalf("list after retire: %q %v", listFinal, err)
	}

	// 7. Graceful degradation when hub does not support rulebooks yet or lacks scope.
	fh.mu.Lock()
	fh.rbErr = &hubapi.WaitingHub{Change: "I6"}
	fh.mu.Unlock()
	a.invalidateRulebookCache("")
	if _, err := call(t, a, "enkeep_rule_list", map[string]any{}); err == nil || !strings.Contains(err.Error(), "hub upgrade required") {
		t.Fatalf("waiting hub error: %v", err)
	}
	fh.mu.Lock()
	fh.rbErr = &hubapi.LedgerDenied{Scope: hubapi.LedgerWriteScope}
	fh.mu.Unlock()
	a.invalidateRulebookCache("")
	if _, err := call(t, a, "enkeep_rule_list", map[string]any{}); err == nil || !strings.Contains(err.Error(), "hub permission not granted") {
		t.Fatalf("no scope error: %v", err)
	}
}

func TestRulebookActionsDoConversationIDPassthrough(t *testing.T) {
	a, _ := toolApp(t)
	fh := newFakeRulebookHub()
	a.rb = rulebook.NewService(fh, nil, time.UTC)

	raw := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

	// Hub ConnectorDoParams passes the authenticated calling conversation in conversation_id.
	_, err := a.connector(t.Context(), "actions.do", raw(map[string]any{
		"contribution":    connectorID,
		"name":            "enkeep_rule_upsert",
		"request_id":      "req-conv-upsert-1",
		"conversation_id": "conv-main-canonical",
		"args": map[string]any{
			"rulebook": "demo-handbook",
			"group":    "ops",
			"key":      "ops.conv-check",
			"text":     "Forward hub conversation_id as caller_session.",
			"priority": 80,
			"skip_llm": true,
		},
	}))
	if err != nil {
		t.Fatalf("actions.do upsert with conversation_id: %v", err)
	}
	if fh.lastWriteReq.CallerSession != "conv-main-canonical" {
		t.Fatalf("write CallerSession = %q, want %q", fh.lastWriteReq.CallerSession, "conv-main-canonical")
	}

	_, err = a.connector(t.Context(), "actions.do", raw(map[string]any{
		"contribution":    connectorID,
		"name":            "enkeep_rule_retire",
		"request_id":      "req-conv-retire-1",
		"conversation_id": "conv-main-canonical",
		"args": map[string]any{
			"rulebook": "demo-handbook",
			"keys":     []string{"ops.conv-check"},
			"reason":   "smoke check complete",
		},
	}))
	if err != nil {
		t.Fatalf("actions.do retire with conversation_id: %v", err)
	}
	if fh.lastWithdrawReq.CallerSession != "conv-main-canonical" {
		t.Fatalf("withdraw CallerSession = %q, want %q", fh.lastWithdrawReq.CallerSession, "conv-main-canonical")
	}
}

func TestRulebookImportToolBatchDescribeDoOnceAndLimits(t *testing.T) {
	a, _ := toolApp(t)
	fh := newFakeRulebookHub()
	a.rb = rulebook.NewService(fh, nil, time.UTC)

	raw := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

	// 1. actions.describe summarizes batch import and blocks credentials before any card.
	descOut, err := a.connector(t.Context(), "actions.describe", raw(map[string]any{
		"contribution": connectorID,
		"name":         "enkeep_rule_import",
		"args": map[string]any{
			"rulebook": "demo-handbook",
			"items": []map[string]any{
				{"key": "ops.a", "group": "ops", "text": "Run automated verification before release.", "priority": 80},
				{"key": "release.b", "group": "release", "text": "Record build checksums on every package.", "priority": 75},
			},
		},
	}))
	if err != nil {
		t.Fatalf("describe enkeep_rule_import: %v", err)
	}
	summary := descOut.(map[string]any)["summary"].(string)
	if !strings.HasPrefix(summary, "enkeep 记忆：") || !strings.Contains(summary, "共 2 条规矩") || !strings.Contains(summary, "demo-handbook") {
		t.Fatalf("unexpected describe summary: %q", summary)
	}

	if _, err := a.connector(t.Context(), "actions.describe", raw(map[string]any{
		"contribution": connectorID,
		"name":         "enkeep_rule_import",
		"args": map[string]any{
			"rulebook": "demo-handbook",
			"items": []map[string]any{
				{"key": "ops.secret", "group": "ops", "text": "Use key " + "sk-ant-" + strings.Repeat("x", 32) + " directly."},
			},
		},
	})); err == nil {
		t.Fatal("describe enkeep_rule_import accepted a credential")
	}

	// Exceeding 200 items is rejected before any card.
	tooMany := make([]map[string]any, rulebookImportMaxItems+1)
	for i := range tooMany {
		tooMany[i] = map[string]any{"text": fmt.Sprintf("Synthetic rule %d.", i)}
	}
	if _, err := a.connector(t.Context(), "actions.describe", raw(map[string]any{
		"contribution": connectorID,
		"name":         "enkeep_rule_import",
		"args":         map[string]any{"rulebook": "demo-handbook", "items": tooMany},
	})); err == nil {
		t.Fatal("describe enkeep_rule_import accepted >200 items")
	}

	// 2. Dry-run previews without writing to Hub.
	dryOut, err := a.connector(t.Context(), "actions.do", raw(map[string]any{
		"contribution":    connectorID,
		"name":            "enkeep_rule_import",
		"request_id":      "req-import-dry",
		"conversation_id": "conv-main-batch",
		"args": map[string]any{
			"rulebook": "demo-handbook",
			"dry_run":  true,
			"items": []map[string]any{
				{"key": "ops.a", "group": "ops", "text": "Run automated verification before release.", "priority": 80, "ext_id": "ext:ops.a:v1"},
				{"key": "release.b", "group": "release", "text": "Record build checksums on every package.", "priority": 75, "ext_id": "ext:release.b:v1"},
			},
		},
	}))
	if err != nil {
		t.Fatalf("dry-run import: %v", err)
	}
	if text := dryOut.(map[string]any)["text"].(string); !strings.Contains(text, "Dry-run import") || !strings.Contains(text, "created=2") || fh.writeCalls != 0 {
		t.Fatalf("unexpected dry-run result: text=%q writes=%d", text, fh.writeCalls)
	}

	// 3. Apply imports in one call, forwards conversation_id as caller_session, and honors doOnce.
	applyPayload := raw(map[string]any{
		"contribution":    connectorID,
		"name":            "enkeep_rule_import",
		"request_id":      "req-import-apply-1",
		"conversation_id": "conv-main-batch",
		"args": map[string]any{
			"rulebook": "demo-handbook",
			"items": []map[string]any{
				{"key": "ops.a", "group": "ops", "text": "Run automated verification before release.", "priority": 80, "ext_id": "ext:ops.a:v1"},
				{"key": "release.b", "group": "release", "text": "Record build checksums on every package.", "priority": 75, "ext_id": "ext:release.b:v1"},
			},
		},
	})
	first, err := a.connector(t.Context(), "actions.do", applyPayload)
	if err != nil {
		t.Fatalf("apply import 1: %v", err)
	}
	second, err := a.connector(t.Context(), "actions.do", applyPayload)
	if err != nil {
		t.Fatalf("apply import 2 (doOnce): %v", err)
	}
	if first.(map[string]any)["text"] != second.(map[string]any)["text"] || fh.writeCalls != 2 {
		t.Fatalf("doOnce failed: first=%v second=%v writes=%d", first, second, fh.writeCalls)
	}
	if fh.lastWriteReq.CallerSession != "conv-main-batch" {
		t.Fatalf("CallerSession = %q, want conv-main-batch", fh.lastWriteReq.CallerSession)
	}

	// 4. Replaying with a new request_id is idempotent (skipped=2, zero additional writes).
	replayOut, err := a.connector(t.Context(), "actions.do", raw(map[string]any{
		"contribution":    connectorID,
		"name":            "enkeep_rule_import",
		"request_id":      "req-import-apply-2",
		"conversation_id": "conv-main-batch",
		"args": map[string]any{
			"rulebook": "demo-handbook",
			"items": []map[string]any{
				{"key": "ops.a", "group": "ops", "text": "Run automated verification before release.", "priority": 80, "ext_id": "ext:ops.a:v1"},
				{"key": "release.b", "group": "release", "text": "Record build checksums on every package.", "priority": 75, "ext_id": "ext:release.b:v1"},
			},
		},
	}))
	if err != nil {
		t.Fatalf("replay import: %v", err)
	}
	if text := replayOut.(map[string]any)["text"].(string); !strings.Contains(text, "created=0") || !strings.Contains(text, "skipped=2") || fh.writeCalls != 2 {
		t.Fatalf("unexpected replay result: text=%q writes=%d", text, fh.writeCalls)
	}
}
