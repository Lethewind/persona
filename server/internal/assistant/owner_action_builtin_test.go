//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
)

func ownerRevision(value int64) *int64 { return &value }

func TestOwnerBuiltinFiveItemsAdvanceCatalogAndSwitchRollback(t *testing.T) {
	s, _, st, book := ownerBuiltinService(t)
	ctx := context.Background()
	live := models.ModelRecord{Revision: 3, Binding: ModelBinding{Provider: "launcher.gw", Model: "live-old"}}
	if err := st.PutSetting(ctx, models.ModelRecordKey("agent.new"), live); err != nil {
		t.Fatal(err)
	}
	storeProfiles(t, st,
		models.ModelProfile{ID: "performance", Name: "Performance", Purposes: map[string]ModelBinding{"agent.new": {Provider: "launcher.gw", Model: "performance-old"}}},
		models.ModelProfile{ID: "economy", Name: "Economy", Purposes: map[string]ModelBinding{"agent.new": {Provider: "launcher.gw", Model: "economy-old"}}})
	if err := st.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "economy"}); err != nil {
		t.Fatal(err)
	}
	items := []map[string]any{
		ownerBuiltinInput("persona_settings", map[string]any{"action": "set", "key": modelProfileBindingsKey, "value": map[string]any{
			"profile": "performance", "purposes": map[string]any{"agent.new": map[string]any{"provider": "launcher.gw", "model": "performance-batch"}}}}),
		ownerBuiltinInput("persona_settings", map[string]any{"action": "set", "key": modelProfileBindingsKey, "value": map[string]any{
			"profile": "economy", "purposes": map[string]any{"agent.new": map[string]any{"provider": "launcher.gw", "model": "economy-batch"}}}}),
		ownerBuiltinInput("persona_settings", map[string]any{"action": "set", "key": "model_profiles.tiers", "value": map[string]any{
			"tier": "batch", "profiles": []string{"performance"}, "launcher": "gw", "model": "tier-batch"}}),
		ownerBuiltinInput("persona_settings", map[string]any{"action": "set", "key": "assistant.limit_fallbacks", "value": []string{"gw"}}),
		ownerBuiltinInput("model_profile_switch", map[string]any{"id": "performance"}),
	}
	batch, instruction, cards := prepareOwnerBuiltins(t, s, book, items, true)
	if len(batch.Items) != 5 || !strings.Contains(instruction, "stop at the first error") {
		t.Fatalf("five-item approval result: %+v\n%s", batch, instruction)
	}
	var batchCard proto.Interaction
	for _, card := range cards {
		if card.ToolName == ownerActionBatchTool {
			batchCard = card
		}
	}
	for _, wanted := range []string{"performance-old", "performance-batch", "economy-old", "economy-batch", "tier-batch", "Item 5/5"} {
		if !strings.Contains(batchCard.Summary, wanted) {
			t.Errorf("batch card lacks %q:\n%s", wanted, batchCard.Summary)
		}
	}
	wantRevisions := []*int64{ownerRevision(1), ownerRevision(2), ownerRevision(3), nil, ownerRevision(4)}
	for i, item := range batch.Items {
		if item.Revision == nil != (wantRevisions[i] == nil) || item.Revision != nil && *item.Revision != *wantRevisions[i] {
			t.Errorf("item %d revision = %v, want %v", i+1, item.Revision, wantRevisions[i])
		}
		if item.Tool == "model_profile_switch" {
			duplicate := item
			duplicate.Canonical = `{"id":"economy","id":"performance"}`
			if result := callOwnerBuiltin(t, s, duplicate); !result.IsError || !strings.Contains(result.Content[0].Text, "duplicate key") {
				t.Fatalf("duplicate-key spelling bypassed the exact switch grant: %+v", result)
			}
		}
		result := callOwnerBuiltin(t, s, item)
		if result.IsError || !strings.Contains(managedToolText(t, result), "completed") {
			t.Fatalf("item %d execution: %+v", i+1, result)
		}
		if pending := s.pendingInteractions(); len(pending) != 0 {
			t.Fatalf("item %d opened another card: %+v", i+1, pending)
		}
	}
	view := profilesOf(t, s)
	if view.Revision != 4 || view.Active != "performance" {
		t.Fatalf("catalog after five items: revision=%d active=%s", view.Revision, view.Active)
	}
	performance := managedProfile(t, s, "performance")
	economy := managedProfile(t, s, "economy")
	if performance.Purposes["agent.new"].Model != "performance-batch" || economy.Purposes["agent.new"].Model != "economy-batch" ||
		performance.Tiers["batch"].Model != "tier-batch" {
		t.Fatalf("planned sequential edits were not saved: performance=%+v economy=%+v", performance, economy)
	}
	if current, err := s.models().ModelRecord(ctx, "agent.new"); err != nil || current.Binding.Model != "performance-batch" {
		t.Fatalf("switch did not apply the profile edited earlier in the same batch: %+v %v", current, err)
	}
	if got := limitFallbacksOf(s.settings(ctx)); !reflect.DeepEqual(got, []string{"gw"}) {
		t.Fatalf("ordinary setting in the batch = %v", got)
	}
	stored, _, err := book.Batch(ctx, batch.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, item := range stored.Items {
		if item.State != ownerActionConsumed || item.Outcome != "done" {
			t.Errorf("item %d audit = %s/%s", i+1, item.State, item.Outcome)
		}
	}
	state, err := s.models().ReadModelProfileState(ctx)
	if err != nil || len(state.Events) != 4 {
		t.Fatalf("per-item model history: %+v %v", state.Events, err)
	}
	for i, action := range []string{"save", "save", "save", "switch"} {
		if state.Events[i].Action != action || len(state.Events[i].Changed) == 0 {
			t.Errorf("event %d = %+v", i, state.Events[i])
		}
	}

	rollback, _, rollbackCards := prepareOwnerBuiltins(t, s, book, []map[string]any{ownerBuiltinInput("model_profile_rollback", map[string]any{})}, true)
	if len(rollback.Items) != 1 || rollback.Items[0].Revision == nil || *rollback.Items[0].Revision != 4 {
		t.Fatalf("rollback approval revision: %+v", rollback.Items)
	}
	if !strings.Contains(rollbackCards[0].Summary, "performance-batch") {
		t.Fatalf("rollback card lacks its exact before image: %+v", rollbackCards)
	}
	if result := callOwnerBuiltin(t, s, rollback.Items[0]); result.IsError {
		t.Fatalf("rollback: %+v", result)
	}
	if current, err := s.models().ModelRecord(ctx, "agent.new"); err != nil || current.Binding.Model != "live-old" {
		t.Fatalf("rollback did not restore the exact before value: %+v %v", current, err)
	}
}

func TestOwnerBuiltinExternalCatalogWriteStopsAtMiddleItem(t *testing.T) {
	s, _, st, book := ownerBuiltinService(t)
	storeProfiles(t, st,
		models.ModelProfile{ID: "performance", Name: "Performance"},
		models.ModelProfile{ID: "economy", Name: "Economy"})
	items := []map[string]any{
		ownerBuiltinInput("persona_settings", map[string]any{"action": "set", "key": modelProfileBindingsKey, "value": map[string]any{
			"profile": "performance", "purposes": map[string]any{"agent.new": map[string]any{"provider": "launcher.gw", "model": "batch-one"}}}}),
		ownerBuiltinInput("persona_settings", map[string]any{"action": "set", "key": modelProfileBindingsKey, "value": map[string]any{
			"profile": "economy", "purposes": map[string]any{"agent.new": map[string]any{"provider": "launcher.gw", "model": "batch-two"}}}}),
		ownerBuiltinInput("persona_settings", map[string]any{"action": "set", "key": "model_profiles.tiers", "value": map[string]any{
			"tier": "later", "profiles": []string{"performance"}, "launcher": "gw", "model": "later-model"}}),
	}
	batch, _, _ := prepareOwnerBuiltins(t, s, book, items, true)
	if result := callOwnerBuiltin(t, s, batch.Items[0]); result.IsError {
		t.Fatalf("first item: %+v", result)
	}
	// This is not the batch's own write. It advances the catalog while item two's
	// exact grant is waiting, so item two and every later grant must stop.
	if _, err := s.models().SaveModelProfile(context.Background(), nil, "economy", models.ProfileActor{Kind: "device"}, func(p *models.ModelProfile, _ bool) error {
		p.Description = "external-edit"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	failed := callOwnerBuiltin(t, s, batch.Items[1])
	if !failed.IsError {
		t.Fatalf("external write was silently rebased: %+v", failed)
	}
	text := failed.Content[0].Text
	for _, wanted := range []string{"item 2/3", "Completed items: [1]", "Items not executed: [3]"} {
		if !strings.Contains(text, wanted) {
			t.Errorf("partial failure lacks %q: %s", wanted, text)
		}
	}
	if managedProfile(t, s, "performance").Purposes["agent.new"].Model != "batch-one" ||
		managedProfile(t, s, "economy").Description != "external-edit" || len(managedProfile(t, s, "economy").Purposes) != 0 {
		t.Fatalf("partial result has wrong saved values")
	}
	if _, exists := managedProfile(t, s, "performance").Tiers["later"]; exists {
		t.Fatal("later item executed after the middle conflict")
	}
	if result := callOwnerBuiltin(t, s, batch.Items[2]); !result.IsError || !strings.Contains(result.Content[0].Text, "stopped") {
		t.Fatalf("stopped later item bypassed the batch failure: %+v", result)
	}
	stored, _, err := book.Batch(context.Background(), batch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.FailedItem != batch.Items[1].ID || stored.Items[0].Outcome != "done" || stored.Items[1].Outcome != "failed" ||
		stored.Items[2].State != ownerActionStopped || stored.Items[2].Outcome != "stopped" {
		t.Fatalf("partial execution audit: %+v", stored)
	}
}

func TestOwnerBuiltinDenialValidationAndRedaction(t *testing.T) {
	s, _, st, book := ownerBuiltinService(t)
	storeProfiles(t, st, models.ModelProfile{ID: "performance", Name: "Performance", Purposes: map[string]ModelBinding{
		"agent.new": {Provider: "launcher.gw", Model: "old"}}})
	before := managedBusinessSnapshot(t, s, st)
	items := []map[string]any{
		ownerBuiltinInput("persona_settings", map[string]any{"action": "set", "key": modelProfileBindingsKey, "value": map[string]any{
			"profile": "performance", "purposes": map[string]any{"agent.new": map[string]any{"provider": "launcher.gw", "model": "denied"}}}}),
		ownerBuiltinInput("model_profile_switch", map[string]any{"id": "performance"}),
	}
	batch, text, _ := prepareOwnerBuiltins(t, s, book, items, false)
	if !strings.Contains(text, "denied") || !reflect.DeepEqual(before, managedBusinessSnapshot(t, s, st)) {
		t.Fatalf("denial changed model state: %s", text)
	}
	for _, item := range batch.Items {
		if item.State != ownerActionDenied || item.ConsumedAt != nil {
			t.Errorf("denied item = %+v", item)
		}
		if result := callOwnerBuiltin(t, s, item); !result.IsError || !strings.Contains(result.Content[0].Text, "denied") {
			t.Errorf("denied exact call bypassed its decision: %+v", result)
		}
	}
	duplicate := batch.Items[1]
	duplicate.Canonical = `{"id":"economy","id":"performance"}`
	if result := callOwnerBuiltin(t, s, duplicate); !result.IsError || !strings.Contains(result.Content[0].Text, "duplicate key") {
		t.Fatalf("duplicate-key spelling bypassed denial: %+v", result)
	}
	if !reflect.DeepEqual(before, managedBusinessSnapshot(t, s, st)) {
		t.Fatal("direct calls after denial changed model state")
	}
	for _, item := range []map[string]any{
		ownerBuiltinInput("persona_settings", map[string]any{"action": "get", "key": modelProfileBindingsKey}),
		ownerBuiltinInput("model_profiles_list", map[string]any{}),
		ownerBuiltinInput("persona_settings", map[string]any{"action": "set", "key": "not_a_setting", "value": true}),
	} {
		if _, err := s.toolOwnerActionPrepare(context.Background(), "server", "main", json.RawMessage(managedJSON(t, map[string]any{"items": []map[string]any{item}}))); err == nil {
			t.Errorf("unsupported/read-only item was accepted: %+v", item)
		}
	}
	display, err := ownerActionItemDisplay(ownerActionItem{Tool: "persona_settings", Canonical: `{"action":"set","key":"assistant.notes","value":{"api_key":"raw-secret","note":"visible"}}`, Display: "before → after"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(display, "raw-secret") || !strings.Contains(display, `"api_key": "***"`) || !strings.Contains(display, "before → after") {
		t.Fatalf("built-in display did not retain RedactArgs: %s", display)
	}
}

func TestOwnerBuiltinValidationFailureAfterGrantStopsBatch(t *testing.T) {
	s, _, st, book := ownerBuiltinService(t)
	storeProfiles(t, st, models.ModelProfile{ID: "performance", Name: "Performance"}, models.ModelProfile{ID: "economy", Name: "Economy"})
	items := []map[string]any{
		ownerBuiltinInput("persona_settings", map[string]any{"action": "set", "key": modelProfileBindingsKey, "value": map[string]any{
			"profile": "performance", "purposes": map[string]any{"agent.new": map[string]any{"provider": "launcher.gw", "model": "batch-one"}}}}),
		ownerBuiltinInput("persona_settings", map[string]any{"action": "set", "key": modelProfileBindingsKey, "value": map[string]any{
			"profile": "economy", "purposes": map[string]any{"agent.new": map[string]any{"provider": "launcher.gw", "model": "batch-two"}}}}),
	}
	batch, _, _ := prepareOwnerBuiltins(t, s, book, items, true)
	if err := s.models().DeleteModelProfile(context.Background(), nil, "performance", models.ProfileActor{Kind: "device"}); err != nil {
		t.Fatal(err)
	}
	result := callOwnerBuiltin(t, s, batch.Items[0])
	if !result.IsError || !strings.Contains(result.Content[0].Text, "item 1/2") || !strings.Contains(result.Content[0].Text, "Items not executed: [2]") {
		t.Fatalf("pre-apply validation failure did not record the stopping point: %+v", result)
	}
	stored, _, err := book.Batch(context.Background(), batch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.FailedItem != batch.Items[0].ID || stored.Items[0].State != ownerActionConsumed || stored.Items[0].Outcome != "failed" ||
		stored.Items[1].State != ownerActionStopped || stored.Items[1].Outcome != "stopped" {
		t.Fatalf("validation failure audit: %+v", stored)
	}
}

func TestOwnerBuiltinCommittedSaveWithReadbackConflictIsCompleted(t *testing.T) {
	s, _, st, book := ownerBuiltinService(t)
	storeProfiles(t, st, models.ModelProfile{ID: "performance", Name: "Performance"}, models.ModelProfile{ID: "economy", Name: "Economy"})
	items := []map[string]any{
		ownerBuiltinInput("persona_settings", map[string]any{"action": "set", "key": modelProfileBindingsKey, "value": map[string]any{
			"profile": "performance", "purposes": map[string]any{"agent.new": map[string]any{"provider": "launcher.gw", "model": "batch-one"}}}}),
		ownerBuiltinInput("persona_settings", map[string]any{"action": "set", "key": modelProfileBindingsKey, "value": map[string]any{
			"profile": "economy", "purposes": map[string]any{"agent.new": map[string]any{"provider": "launcher.gw", "model": "batch-two"}}}}),
	}
	batch, _, _ := prepareOwnerBuiltins(t, s, book, items, true)
	var hookErr error
	hook := func() {
		var ps models.ModelProfiles
		if _, err := st.Setting(context.Background(), models.ModelProfilesKey, &ps); err != nil {
			hookErr = err
			return
		}
		// Simulate an independent writer after the atomic save and before its
		// read-back. The approved purposes stay committed; a new field differs.
		ps.Profiles[0].Description = "external-after-save"
		ps.Revision++
		hookErr = st.memStore.PutSetting(context.Background(), models.ModelProfilesKey, ps)
	}
	s.store().(*ownerBuiltinTestStore).afterPutProfiles.Store(&hook)
	result := callOwnerBuiltin(t, s, batch.Items[0])
	if hookErr != nil {
		t.Fatal(hookErr)
	}
	if !result.IsError || !strings.Contains(result.Content[0].Text, "Completed items: [1]") ||
		!strings.Contains(result.Content[0].Text, "Items not executed: [2]") || !strings.Contains(result.Content[0].Text, "stopping item completed") {
		t.Fatalf("committed save/read-back conflict was misreported: %+v", result)
	}
	performance := managedProfile(t, s, "performance")
	if performance.Purposes["agent.new"].Model != "batch-one" || performance.Description != "external-after-save" {
		t.Fatalf("committed value or external read-back edit was lost: %+v", performance)
	}
	stored, _, err := book.Batch(context.Background(), batch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.FailedItem != batch.Items[0].ID || stored.Items[0].Outcome != "done" || stored.Items[1].State != ownerActionStopped {
		t.Fatalf("completed/read-back failure audit: %+v", stored)
	}
}

func TestOwnerBuiltinRejectsEditingAnEmptyProfileCatalog(t *testing.T) {
	s, _, st, _ := ownerBuiltinService(t)
	items := []map[string]any{ownerBuiltinInput("persona_settings", map[string]any{"action": "set", "key": modelProfileBindingsKey, "value": map[string]any{
		"profile": "performance", "purposes": map[string]any{"agent.new": map[string]any{"provider": "launcher.gw", "model": "first-save"}}}})}
	args := json.RawMessage(managedJSON(t, map[string]any{"items": items}))
	before, puts := profileStoreSnapshot(st.memStore)
	if _, err := s.toolOwnerActionPrepare(context.Background(), "server", "main", args); !errors.Is(err, models.ErrModelProfileEmpty) {
		t.Fatalf("empty catalog approval: %v", err)
	}
	requireProfileStoreUnchanged(t, st.memStore, before, puts)
	if len(s.pendingInteractions()) != 0 {
		t.Fatal("an edit of the empty catalog opened a confirmation card")
	}
}

func TestOwnerBuiltinOrphanTaskClearOnly(t *testing.T) {
	s, _, st, book := ownerBuiltinService(t)
	setTasks(s)
	key := models.ModelKey("task.gone")
	record := models.ModelRecord{Revision: 7, Binding: ModelBinding{Provider: "launcher.gw", Model: "orphan-old", Effort: "low"}}
	if err := st.PutSetting(context.Background(), models.ModelRecordKey("task.gone"), record); err != nil {
		t.Fatal(err)
	}
	batch, _, cards := prepareOwnerBuiltins(t, s, book, []map[string]any{
		ownerBuiltinInput("persona_settings", map[string]any{"action": "set", "key": key, "value": nil}),
	}, true)
	if len(cards) != 2 || !strings.Contains(cards[0].Summary+cards[1].Summary, "orphan-old") {
		t.Fatalf("orphan clear card lacks exact before image: %+v", cards)
	}
	if result := callOwnerBuiltin(t, s, batch.Items[0]); result.IsError {
		t.Fatalf("orphan clear: %+v", result)
	}
	var cleared models.ModelRecord
	if found, err := st.Setting(context.Background(), models.ModelRecordKey("task.gone"), &cleared); err != nil || !found ||
		cleared.Revision != 8 || cleared.Binding != (ModelBinding{}) {
		t.Fatalf("orphan override after approved clear: found=%v record=%+v err=%v", found, cleared, err)
	}

	if err := st.PutSetting(context.Background(), models.ModelRecordKey("task.other-gone"), models.ModelRecord{Revision: 4,
		Binding: ModelBinding{Provider: "launcher.gw", Model: "still-present"}}); err != nil {
		t.Fatal(err)
	}
	before := managedBusinessSnapshot(t, s, st)
	result := callOwnerBuiltin(t, s, ownerActionItem{Tool: "persona_settings", Canonical: managedJSON(t, map[string]any{
		"action": "set", "key": models.ModelKey("task.other-gone"), "value": "launcher.gw"})})
	if !result.IsError || !strings.Contains(result.Content[0].Text, "only value null") {
		t.Fatalf("nonexistent task accepted a non-empty binding: %+v", result)
	}
	if !reflect.DeepEqual(before, managedBusinessSnapshot(t, s, st)) {
		t.Fatal("rejected non-empty orphan binding changed model state")
	}
}
