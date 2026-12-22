package settings

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestParseBatchRequest(t *testing.T) {
	// Single-item calls must remain untouched (isBatch=false).
	for _, raw := range []string{
		`{}`,
		`{"action":"list"}`,
		`{"action":"get","key":"tasks.trust"}`,
		`{"action":"set","key":"assistant.orchestration_policy","value":"model_led"}`,
		`{"action":"remove","key":"urgent_call.rules","id":"rule-1"}`,
		`{"action":"list","scope":"device"}`,
	} {
		if _, isBatch, err := ParseBatchRequest(json.RawMessage(raw)); err != nil || isBatch {
			t.Fatalf("ParseBatchRequest(%s) = (isBatch=%v, err=%v), want (false, nil)", raw, isBatch, err)
		}
	}

	// Valid batch without action and with action="batch".
	for _, raw := range []string{
		`{"changes":[{"action":"set","key":"assistant.orchestration_policy","value":"model_led"},{"action":"remove","key":"urgent_call.rules","id":"r1"}],"reason":"Switch mode","user_quote":"turn on model_led"}`,
		`{"action":"batch","changes":[{"action":"add","key":"tasks.trust","value":{"directory":"/srv/app","machine":"box"}},{"action":"add","key":"tasks.trust","value":{"machine":"box","directory":"/srv/app"}}]}`,
	} {
		req, isBatch, err := ParseBatchRequest(json.RawMessage(raw))
		if err != nil || !isBatch || len(req.Changes()) != 2 {
			t.Fatalf("ParseBatchRequest(%s) = (len=%d, isBatch=%v, err=%v)", raw, len(req.Changes()), isBatch, err)
		}
	}

	// Canonical JSON matches across key order & whitespace, and remove id normalizes into value.
	req, isBatch, err := ParseBatchRequest(json.RawMessage(`{
		"changes":[
			{"action":"set","key":"k1","value":{"b":2,"a":1}},
			{"action":"set","key":"k1","value":{"a":1,"b":2}},
			{"action":"remove","key":"k2","id":"item-9"}
		]
	}`))
	if err != nil || !isBatch {
		t.Fatalf("canonical parse failed: isBatch=%v err=%v", isBatch, err)
	}
	if req.Changes()[0].CanonicalValue() != req.Changes()[1].CanonicalValue() {
		t.Fatalf("canonical mismatch: %q vs %q", req.Changes()[0].CanonicalValue(), req.Changes()[1].CanonicalValue())
	}
	if string(req.Changes()[2].Value()) != `"item-9"` {
		t.Fatalf("remove id normalization = %s, want %q", req.Changes()[2].Value(), `"item-9"`)
	}

	// Invalid batch inputs must all be rejected cleanly.
	oversized := make([]map[string]any, MaxBatchChanges+1)
	for i := range oversized {
		oversized[i] = map[string]any{"action": "set", "key": "assistant.notes", "value": "x"}
	}
	oversizedRaw, _ := json.Marshal(map[string]any{"changes": oversized})
	for _, bad := range []string{
		`{"action":"batch"}`,
		`{"action":"batch","changes":null}`,
		`{"changes":[]}`,
		`{"changes":"not-an-array"}`,
		`{"action":"set","changes":[{"action":"set","key":"a","value":1}]}`,
		`{"key":"a","changes":[{"action":"set","key":"a","value":1}]}`,
		`{"value":1,"changes":[{"action":"set","key":"a","value":1}]}`,
		`{"id":"x","changes":[{"action":"set","key":"a","value":1}]}`,
		`{"scope":"device","changes":[{"action":"set","key":"a","value":1}]}`,
		`{"target":"t1","changes":[{"action":"set","key":"a","value":1}]}`,
		`{"unknown_field":1,"changes":[{"action":"set","key":"a","value":1}]}`,
		`{"changes":[{"action":"get","key":"a"}]}`,
		`{"changes":[{"action":"batch","key":"a"}]}`,
		`{"changes":[{"action":"set","key":""}]}`,
		`{"changes":[{"action":"set","key":"a","extra":1}]}`,
		string(oversizedRaw),
	} {
		if _, isBatch, err := ParseBatchRequest(json.RawMessage(bad)); err == nil || !isBatch {
			t.Fatalf("expected batch error for %s, got isBatch=%v err=%v", bad, isBatch, err)
		}
	}
}

func TestEvaluateTrustChangeSequentialAndPrune(t *testing.T) {
	homes := map[string]TrustHome{
		"box": NewTrustHome("/srv/me", "/data/srv/me"),
	}
	lookup := func(q string) TrustDevice {
		if strings.EqualFold(q, "box") || strings.EqualFold(q, "Work Box") {
			return NewTrustDevice(true, "box", "Work Box", homes["box"])
		}
		return TrustDevice{}
	}
	known := func() string { return "box" }

	// Narrowing trust: remove parent, then add child -> both effective, working holds child only.
	initial := map[string]bool{
		"box|/srv/me/src/repo|edit": true,
		"retired|/srv/old/a|edit":   true,
		"retired|/srv/old/b|edit":   true,
	}
	working := maps.Clone(initial)
	var steps []TrustStep
	for _, tc := range []struct {
		action string
		val    string
		wantCh bool
	}{
		{"remove", `{"machine":"box","directory":"~/src/repo"}`, true},
		{"add", `{"machine":"box","directory":"/data/srv/me/src/repo/sub"}`, true},
		{"add", `{"machine":"box","directory":"/srv/me/src/repo/sub/deep"}`, false}, // covered by previous step
		{"remove", `{"machine":"RETIRED","directory":"/srv/old/a/"}`, true},
		{"remove", `{"machine":"retired","directory":"/srv/old/a"}`, false}, // idempotent duplicate offline remove
	} {
		step, err := EvaluateTrustChange(initial, working, homes, tc.action, json.RawMessage(tc.val), lookup, known)
		if err != nil {
			t.Fatalf("%s %s failed: %v", tc.action, tc.val, err)
		}
		if step.Changed() != tc.wantCh {
			t.Fatalf("%s %s changed=%v want=%v (noop=%q)", tc.action, tc.val, step.Changed(), tc.wantCh, step.NoopSummary())
		}
		if step.Changed() {
			steps = append(steps, step)
		}
	}
	kept := PruneCancelledTrustSteps(initial, working, steps)
	if len(kept) != 3 {
		t.Fatalf("kept steps = %d, want 3", len(kept))
	}
	wantFinal := map[string]bool{
		"box|/srv/me/src/repo/sub|edit": true,
		"retired|/srv/old/b|edit":       true,
	}
	if !maps.Equal(working, wantFinal) {
		t.Fatalf("working = %v, want %v", working, wantFinal)
	}

	// Net cancellation: add X then remove X on empty initial -> pruned to 0 steps.
	emptyInit := map[string]bool{}
	cancelWork := map[string]bool{}
	s1, err := EvaluateTrustChange(emptyInit, cancelWork, homes, "add", json.RawMessage(`{"machine":"box","directory":"~/src/tmp"}`), lookup, known)
	if err != nil || !s1.Changed() {
		t.Fatalf("cancel add: %+v %v", s1, err)
	}
	s2, err := EvaluateTrustChange(emptyInit, cancelWork, homes, "remove", json.RawMessage(`{"machine":"box","directory":"~/src/tmp"}`), lookup, known)
	if err != nil || !s2.Changed() {
		t.Fatalf("cancel remove: %+v %v", s2, err)
	}
	if kept := PruneCancelledTrustSteps(emptyInit, cancelWork, []TrustStep{s1, s2}); len(kept) != 0 {
		t.Fatalf("expected cancelled trust steps to prune to 0, got %d", len(kept))
	}
}

func TestBatchCardSummaryToolInputAndRedaction(t *testing.T) {
	entries := []BatchCardEntry{
		NewBatchCardEntry("Task orchestration", "assistant.orchestration_policy", "set",
			"Task orchestration: guided -> model_led", json.RawMessage(`"model_led"`), nil, false, "d1"),
		NewBatchCardEntry("Lead acceptance guidance", "assistant.leader_acceptance_prompt", "set",
			"Lead acceptance guidance:\nline A\nline B", json.RawMessage(`"line B"`), NewPreview("line A", "line B", "Applies next turn."), false, "d2"),
		NewBatchCardEntry("Provider API key", "provider.api_key", "set",
			RedactSensitiveSummary("Provider API key", "set"), json.RawMessage(`"top-secret-9999"`), nil, true, "d3"),
	}
	for _, tc := range []struct {
		lang       i18n.Lang
		wantHeader string
	}{
		{i18n.En, "Apply 3 setting changes:"},
		{i18n.ZhHans, "批量更改 3 项设置："},
		{i18n.Ja, "3 件の設定を一括変更します："},
	} {
		sum := FormatBatchSummary(tc.lang, entries)
		if !strings.HasPrefix(sum, tc.wantHeader) {
			t.Errorf("lang %s summary = %q, want header %q", tc.lang, sum, tc.wantHeader)
		}
		if !strings.Contains(sum, "2. Lead acceptance guidance:\n   line A\n   line B") {
			t.Errorf("lang %s did not indent multi-line diff:\n%s", tc.lang, sum)
		}
		if strings.Contains(sum, "top-secret-9999") {
			t.Errorf("lang %s leaked secret into summary:\n%s", tc.lang, sum)
		}
	}

	raw := BatchCardToolInput(entries)
	if strings.Contains(string(raw), "top-secret-9999") {
		t.Fatalf("secret leaked into BatchCardToolInput: %s", string(raw))
	}
	var decoded struct {
		Action  string           `json:"action"`
		Count   int              `json:"count"`
		Changes []map[string]any `json:"changes"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal BatchCardToolInput: %v", err)
	}
	if decoded.Action != BatchAction || decoded.Count != 3 || len(decoded.Changes) != 3 {
		t.Fatalf("unexpected BatchCardToolInput shape: %+v", decoded)
	}
	if decoded.Changes[1]["before"] != "line A" || decoded.Changes[1]["after"] != "line B" || decoded.Changes[1]["note"] != "Applies next turn." {
		t.Fatalf("preview missing in batch tool_input: %+v", decoded.Changes[1])
	}
	if decoded.Changes[2]["redacted"] != true {
		t.Fatalf("sensitive item not redacted: %+v", decoded.Changes[2])
	}
	for _, forbidden := range []string{"value", "before", "after"} {
		if _, exists := decoded.Changes[2][forbidden]; exists {
			t.Fatalf("sensitive item must not expose %q: %+v", forbidden, decoded.Changes[2])
		}
	}

	// Single-entry collapse emits single-item ToolInput (no top-level changes array).
	singleRaw := BatchCardToolInput(entries[:1])
	if strings.Contains(string(singleRaw), `"changes"`) || !strings.Contains(string(singleRaw), `"assistant.orchestration_policy"`) {
		t.Fatalf("single-entry ToolInput did not collapse cleanly: %s", string(singleRaw))
	}

	// Digest changes if entry order or extra trust digest changes.
	dA := BatchDigest(entries, "trust-a")
	dB := BatchDigest(entries, "trust-b")
	dReordered := BatchDigest([]BatchCardEntry{entries[1], entries[0], entries[2]}, "trust-a")
	if dA == dB || dA == dReordered {
		t.Fatalf("BatchDigest failed to distinguish changes: dA=%s dB=%s dReordered=%s", dA, dB, dReordered)
	}
}

func TestPrepareAndApplyBatchUnitConflictsAndStale(t *testing.T) {
	ctx := t.Context()
	state := map[string]string{"a": "v1", "b": "v1"}
	var applyLog []string

	writeErr := errors.New("write disk full")
	makeHooks := func(failKey string) BatchHooks {
		staged := map[string]string{}
		return NewBatchHooks(
			nil,
			nil,
			func(context.Context) (map[string]bool, map[string]TrustHome, error) { return nil, nil, nil },
			func(context.Context, string) TrustDevice { return TrustDevice{} },
			func(context.Context) string { return "" },
			func(context.Context, map[string]bool, map[string]bool) error { return nil },
			func(_ context.Context, action, key string, value json.RawMessage, _ i18n.Lang) (PreparedSetting, error) {
				next := strings.Trim(strings.TrimSpace(string(value)), `"`)
				before := state[key]
				if before == next {
					return NewPreparedSettingNoop(key + " is unchanged"), nil
				}
				entry := NewBatchCardEntry(key, key, action, key+": "+before+" -> "+next, value, nil, false, ProposalDigest(key, action, before, next))
				staged[key] = next
				return NewPreparedSetting(entry, proto.DecisionDirection, false, func(context.Context) (string, error) {
					t.Fatal("batch invoked a single-item writer")
					return "", nil
				}), nil
			},
		).WithAtomicCommit(func(context.Context, map[string]bool) (BatchCommit, error) {
			return func(context.Context) (map[string]string, error) {
				if _, fail := staged[failKey]; fail {
					return nil, writeErr
				}
				maps.Copy(state, staged)
				for _, key := range slices.Sorted(maps.Keys(staged)) {
					applyLog = append(applyLog, key+"="+staged[key])
				}
				return staged, nil
			}, nil
		})
	}

	// Coupled alias conflict rejected.
	for _, raw := range []string{
		`{"changes":[{"action":"set","key":"assistant.delivery_gate","value":"merged"},{"action":"set","key":"assistant.done_needs_delivery","value":false}]}`,
		`{"changes":[{"action":"set","key":"assistant.auto_supervision_mode","value":"all"},{"action":"set","key":"assistant.auto_supervision_messages","value":false}]}`,
		`{"changes":[{"action":"set","key":"assistant.recording_days","value":7},{"action":"set","key":"assistant.recording_audio_days","value":30}]}`,
		`{"changes":[{"action":"set","key":"a","value":"v2"},{"action":"set","key":"a","value":"v3"}]}`,
	} {
		req, _, err := ParseBatchRequest(json.RawMessage(raw))
		if err != nil {
			t.Fatalf("parse %s: %v", raw, err)
		}
		if _, err := PrepareBatch(ctx, req, i18n.En, makeHooks("")); err == nil || !strings.Contains(err.Error(), "conflicts with an earlier change") {
			t.Fatalf("expected conflict error for %s, got %v", raw, err)
		}
	}

	// Exact duplicate dedup + stale detection before any write.
	req, _, err := ParseBatchRequest(json.RawMessage(`{"changes":[{"action":"set","key":"a","value":"v2"},{"action":"set","key":"a","value":"v2"},{"action":"set","key":"b","value":"v2"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := PrepareBatch(ctx, req, i18n.En, makeHooks(""))
	if err != nil {
		t.Fatal(err)
	}
	if plan.FooterKeys() != "a, b" {
		t.Fatalf("FooterKeys = %q, want %q", plan.FooterKeys(), "a, b")
	}

	// Mutate "b" concurrently before ApplyBatch -> must fail with ErrStale and NOT apply "a".
	state["b"] = "concurrent"
	if _, err := ApplyBatch(ctx, req, i18n.En, makeHooks(""), plan, plan.Summary(), plan.Digest()); !errors.Is(err, approval.ErrStale) {
		t.Fatalf("expected ErrStale on concurrent write, got %v", err)
	}
	if len(applyLog) != 0 || state["a"] != "v1" {
		t.Fatalf("stale batch applied partial state: log=%v state=%v", applyLog, state)
	}

	// A failed commit leaves both values and the write log unchanged.
	state["b"] = "v1"
	if _, err := ApplyBatch(ctx, req, i18n.En, makeHooks("b"), plan, plan.Summary(), plan.Digest()); !errors.Is(err, writeErr) {
		t.Fatalf("expected commit failure, got %v", err)
	}
	if len(applyLog) != 0 || state["a"] != "v1" || state["b"] != "v1" {
		t.Fatalf("failed commit changed state: log=%v state=%v", applyLog, state)
	}

	// Durable execution (prepared == nil) re-prepares from scratch, verifies summary+digest, and applies all items.
	state["a"] = "v1"
	state["b"] = "v1"
	applyLog = nil
	out, err := ApplyBatch(ctx, req, i18n.En, makeHooks(""), nil, plan.Summary(), plan.Digest())
	if err != nil {
		t.Fatalf("durable ApplyBatch(prepared=nil) failed: %v", err)
	}
	if !slices.Equal(applyLog, []string{"a=v2", "b=v2"}) || !strings.Contains(out, "Applied 2 setting changes:") {
		t.Fatalf("durable ApplyBatch log=%v out=%q", applyLog, out)
	}
}

func TestMarshalAndParseBatchDurable(t *testing.T) {
	req, isBatch, err := ParseBatchRequest(json.RawMessage(`{
		"action": "batch",
		"reason": "configure workspace",
		"user_quote": "apply both",
		"changes": [
			{"action": "set", "key": "assistant.orchestration_policy", "value": "model_led"},
			{"action": "add", "key": "tasks.trust", "value": {"machine": "box", "directory": "~/app"}}
		]
	}`))
	if err != nil || !isBatch {
		t.Fatalf("ParseBatchRequest = (%v, %v)", isBatch, err)
	}
	raw, err := MarshalBatchDurable(req)
	if err != nil {
		t.Fatalf("MarshalBatchDurable: %v", err)
	}
	if approval.ContainsCredential(raw) {
		t.Fatalf("non-secret durable batch unexpectedly flagged as credential: %s", raw)
	}
	decoded, err := ParseBatchDurable(raw)
	if err != nil {
		t.Fatalf("ParseBatchDurable: %v", err)
	}
	if decoded.Reason() != "configure workspace" || decoded.UserQuote() != "apply both" || len(decoded.Changes()) != 2 {
		t.Fatalf("decoded mismatch: %+v", decoded)
	}
	if decoded.Changes()[0].Key() != "assistant.orchestration_policy" || decoded.Changes()[1].Key() != "tasks.trust" {
		t.Fatalf("decoded keys = %+v", decoded.Changes())
	}

	// Secret-named fields nested inside a setting value must still be rejected by ContainsCredential.
	secretReq, _, err := ParseBatchRequest(json.RawMessage(`{
		"changes": [{"action": "set", "key": "assistant.custom", "value": {"api_token": "tok_123"}}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	secretRaw, err := MarshalBatchDurable(secretReq)
	if err != nil {
		t.Fatal(err)
	}
	if !approval.ContainsCredential(secretRaw) {
		t.Fatalf("expected secret-valued durable batch to be rejected by ContainsCredential: %s", secretRaw)
	}

	if _, err := ParseBatchDurable(json.RawMessage(`{"changes":[],"unknown":1}`)); err == nil {
		t.Fatal("expected unknown field in durable payload to fail")
	}
}

func TestPrepareAndApplyBatchModelTiersMergeAndConflicts(t *testing.T) {
	ctx := t.Context()
	var calls []int
	hooks := NewBatchHooks(nil, nil, nil, nil, nil, nil,
		func(callCtx context.Context, action, key string, value json.RawMessage, _ i18n.Lang) (PreparedSetting, error) {
			n := 1
			if st := batchTierStateFrom(callCtx); st != nil {
				n = len(st.items)
			}
			calls = append(calls, n)
			e := NewBatchCardEntry(key, key, action, key+": "+string(value), value, nil, false, ProposalDigest(key, action, "", string(value)))
			return NewPreparedSetting(e, proto.DecisionDirection, true, func(context.Context) (string, error) { return "applied " + key, nil }), nil
		},
	)
	parseTiers := func(vals ...string) BatchRequest {
		t.Helper()
		parts := make([]string, len(vals))
		for i, v := range vals {
			parts[i] = `{"action":"set","key":"model_profiles.tiers","value":` + v + `}`
		}
		req, ok, err := ParseBatchRequest(json.RawMessage(`{"action":"batch","changes":[` + strings.Join(parts, ",") + `]}`))
		if err != nil || !ok {
			t.Fatalf("ParseBatchRequest=(%v,%v)", ok, err)
		}
		return req
	}

	// Distinct tiers plus exact duplicate merge into one prepareSetting call with 2 unique items.
	req := parseTiers(`{"tier":"core","launcher":"agy","model":"core_m"}`, `{"tier":"core","launcher":"agy","model":"core_m"}`, `{"tier":"dev","launcher":"agy","model":"coding_m"}`)
	plan, err := PrepareBatch(ctx, req, i18n.En, hooks)
	if err != nil || !slices.Equal(calls, []int{2}) || len(plan.entries) != 1 || plan.FooterKeys() != modelTiersSettingKey {
		t.Fatalf("PrepareBatch=(%v,%v)", calls, err)
	}
	if out, err := ApplyBatch(ctx, req, i18n.En, hooks, plan, plan.Summary(), plan.Digest()); err != nil || !strings.Contains(out, "duplicate change skipped") {
		t.Fatalf("ApplyBatch=(%q,%v)", out, err)
	}

	// Same tier across disjoint profiles merges cleanly (RestoreArgs shape).
	calls = nil
	if _, err := PrepareBatch(ctx, parseTiers(`{"tier":"dev","launcher":"fast","profiles":["economy"]}`, `{"tier":"dev","launcher":"codex","profiles":["performance"]}`), i18n.En, hooks); err != nil || !slices.Equal(calls, []int{2}) {
		t.Fatalf("disjoint=(%v,%v)", calls, err)
	}

	// Conflicting same (profile, tier) edits and invalid payloads fail before prepareSetting.
	const conflict = "change #2 (model_profiles.tiers): conflicts with an earlier change"
	for _, tc := range []struct{ name, a, b, want string }{
		{"same default", `{"tier":"core","model":"a"}`, `{"tier":"core","model":"b"}`, conflict},
		{"at prefix", `{"tier":"core","model":"a"}`, `{"tier":"@core","model":"b"}`, conflict},
		{"all vs explicit", `{"tier":"dev","model":"a"}`, `{"tier":"dev","model":"b","profiles":["economy"]}`, conflict},
		{"explicit vs all", `{"tier":"dev","model":"a","profiles":["economy"]}`, `{"tier":"dev","model":"b"}`, conflict},
		{"overlap explicit", `{"tier":"dev","model":"a","profiles":["economy","performance"]}`, `{"tier":"dev","model":"b","profiles":["performance"]}`, conflict},
		{"invalid item 2", `{"tier":"core","model":"a"}`, `{"tier":"dev","unknown_field":true}`, "change #2 (model_profiles.tiers):"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls = nil
			if _, err := PrepareBatch(ctx, parseTiers(tc.a, tc.b), i18n.En, hooks); err == nil || !strings.Contains(err.Error(), tc.want) || len(calls) != 0 {
				t.Fatalf("err=%v calls=%v want %q", err, calls, tc.want)
			}
		})
	}
}
