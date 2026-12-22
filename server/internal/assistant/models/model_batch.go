package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/settings"
)

// BatchRows includes the parents used to resolve inherited model choices.
func BatchRows(req settings.BatchRequest) map[string]any {
	rows := map[string]any{}
	for _, change := range req.Changes() {
		key := change.Key()
		if id, ok := strings.CutPrefix(key, ModelKeyPrefix); ok {
			rows[ModelRecordKey(id)] = new(ModelRecord)
		} else if strings.HasPrefix(key, "model_profiles.") {
			rows[ModelProfilesKey] = new(json.RawMessage)
			rows[ModelProfileStateKey] = new(ModelProfileState)
		} else if key != "assistant.launcher" {
			continue
		}
		if rows[LaunchersManagedKey] == nil {
			for _, id := range ModelCategoryIDs {
				rows[ModelRecordKey(id)] = new(ModelRecord)
			}
			rows[LaunchersManagedKey] = new(json.RawMessage)
		}
	}
	return rows
}

// Stage replaces only the binding, preserving the existing pool and fallback list.
func (p ModelGroupPreparation) Stage(b *settings.BatchRows) error {
	key := ModelRecordKey(p.purpose.ID)
	old, ok := b.Snapshot(key).(*ModelRecord)
	if !ok || old.Revision != p.Revision() {
		return approvalops.ErrStale
	}
	if err := checkExternalPurpose(p.binding); err != nil {
		return err
	}
	old.Binding, old.Revision = p.binding, old.Revision+1
	b.Put(key, *old)
	return nil
}

// StageProfiles uses the same private catalog as tier planning. The audit history
// and the final catalog are published together, regardless of edit order.
func (c *Component) StageProfiles(ctx context.Context, after map[string]ModelProfile) func(*settings.BatchRows) error {
	return func(b *settings.BatchRows) error {
		state := b.Snapshot(ModelProfileStateKey).(*ModelProfileState)
		plan := OwnerProfilePlanFrom(ctx)
		state.recordBatchEdit(plan.Profiles, after, time.Now().UTC())
		b.Put(ModelProfileStateKey, state)
		if !b.Writing(ModelProfilesKey) {
			b.AfterCommit(func(ctx context.Context) { c.host.ProfileChanged(ctx); c.ProfileEvent(ctx, state.Active) })
		}
		b.Put(ModelProfilesKey, &plan.Profiles)
		return nil
	}
}

// recordBatchEdit adds the same save history to the private catalog that will be committed with it.
func (st *ModelProfileState) recordBatchEdit(before ModelProfiles, after map[string]ModelProfile, now time.Time) {
	event := ModelProfileEvent{At: now, Action: "save", By: ProfileActor{Kind: "assistant"}}
	for _, p := range before.Profiles {
		next, ok := after[p.ID]
		if !ok {
			continue
		}
		fields := ModelProfileChangedFields(p, next)
		if len(fields) == 0 {
			continue
		}
		next.UpdatedAt = now
		after[p.ID] = next
		for _, field := range fields {
			if strings.HasPrefix(field, "tiers.") {
				field = p.ID + "." + field
			} else {
				event.To = p.ID
			}
			event.Changed = append(event.Changed, field)
		}
	}
	st.record(event)
}

// AdvanceOwnerProfilePlan applies one prepared catalog write only to the
// batch's private planning snapshot. The database remains untouched until each
// approved direct call passes its exact revision and display checks.
func AdvanceOwnerProfilePlan(ctx context.Context, revision *int64, afterProfiles map[string]ModelProfile, clearProfiles bool) error {
	plan := OwnerProfilePlanFrom(ctx)
	if plan == nil || !plan.Loaded || revision == nil || (!clearProfiles && len(afterProfiles) == 0) {
		return errors.New("a model-profile batch write did not produce its complete planned after-image")
	}
	if clearProfiles {
		plan.Profiles = ModelProfiles{Revision: *revision + 1}
		return nil
	}
	for id, after := range afterProfiles {
		i := -1
		for j := range plan.Profiles.Profiles {
			if plan.Profiles.Profiles[j].ID == id {
				i = j
				break
			}
		}
		if i < 0 {
			return fmt.Errorf("planned model profile %s disappeared", id)
		}
		plan.Profiles.Profiles[i] = CloneModelProfile(after)
	}
	plan.Profiles.Revision = *revision + 1
	return nil
}

// LockBatchWrites keeps a batch out of the gap between a profile switch's
// binding check and its unconditional write. The caller defers the returned unlock.
func (c *Component) LockBatchWrites(values map[string]any) func() {
	for key := range values {
		if key == ModelProfilesKey || strings.HasPrefix(key, ModelKeyPrefix) {
			c.LockModels()
			return c.UnlockModels
		}
	}
	return func() {}
}
