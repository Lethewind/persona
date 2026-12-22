package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type overrideStore interface {
	SettingWithRevision(context.Context, string, any) (int64, bool, error)
	CompareSettingsRevisions(context.Context, map[string]int64, map[string]any) (map[string]int64, bool, error)
}

type overrideFields struct {
	Binding   map[assistantwire.ModelOverrideField]json.RawMessage `json:"binding,omitempty"`
	Speed     json.RawMessage                                      `json:"speed,omitempty"`
	Fallbacks json.RawMessage                                      `json:"fallbacks,omitempty"`
}

type overrideRow struct {
	raw      json.RawMessage
	revision int64 // database row revision, independent of the revision in record
	record   ModelRecord
}

// replace changes only the fields in the reset contract. Work from the saved JSON so fields from an older or newer
// writer (including the old runtime selector) survive the round trip.
func (r overrideRow) replace(id string, fields overrideFields) (overrideRow, overrideFields, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(r.raw, &doc); err != nil {
		return overrideRow{}, overrideFields{}, err
	}
	var binding map[string]json.RawMessage
	// A row with an explicit model choice already has an object for binding.
	if err := json.Unmarshal(doc["binding"], &binding); err != nil {
		return overrideRow{}, overrideFields{}, err
	}
	before := overrideFields{Binding: make(map[assistantwire.ModelOverrideField]json.RawMessage)}
	for _, field := range assistantwire.ModelOverrideFields {
		key := string(field)
		if old, ok := binding[key]; ok {
			before.Binding[field] = old
		}
		replaceOverrideField(binding, key, fields.Binding[field])
	}
	payload, err := json.Marshal(binding)
	if err != nil {
		return overrideRow{}, before, err
	}
	doc["binding"] = payload
	if id == PurposeSupervise && r.record.Role != nil {
		var role map[string]json.RawMessage
		if err := json.Unmarshal(doc["role"], &role); err != nil {
			return overrideRow{}, before, err
		}
		before.Speed, before.Fallbacks = role["speed"], role["fallbacks"]
		replaceOverrideField(role, "speed", fields.Speed)
		replaceOverrideField(role, "fallbacks", fields.Fallbacks)
		doc["role"], err = json.Marshal(role)
		if err != nil {
			return overrideRow{}, before, err
		}
	}
	doc["revision"] = strconv.AppendInt(nil, r.record.Revision+1, 10)
	next := overrideRow{revision: r.revision}
	next.raw, err = json.Marshal(doc)
	if err == nil {
		err = json.Unmarshal(next.raw, &next.record)
	}
	return next, before, err
}

func replaceOverrideField(target map[string]json.RawMessage, field string, value json.RawMessage) {
	if value == nil {
		delete(target, field)
	} else {
		target[field] = value
	}
}

type overrideChange struct {
	row    overrideRow
	before overrideFields
}

type overridePlan struct {
	store   overrideStore
	inputs  inheritanceInputs
	live    modelEvaluator
	next    modelEvaluator
	rows    map[string]overrideRow
	changes map[string]overrideChange
	// profiles is a model profile catalog write that commits with the purpose rows (Switch all models' Agent presets
	// and their undo); nil when the plan leaves the profiles alone.
	profiles *overrideProfilesWrite
	// profileState is the active model profile state written alongside profiles when a balanced switch auto-creates a
	// profile or its undo removes it; nil when the active profile does not change.
	profileState *overrideProfileStateWrite
}

// overrideProfilesWrite is the model profile catalog a plan writes, checked against its database row revision.
type overrideProfilesWrite struct {
	revision int64
	value    ModelProfiles
}

// overrideProfileStateWrite is the active model profile state a plan writes, checked against its database row revision.
type overrideProfileStateWrite struct {
	revision int64
	value    ModelProfileState
}

func (p *overridePlan) purpose(id string) (ModelPurpose, bool) {
	if i := slices.IndexFunc(p.inputs.purposes, func(row ModelPurpose) bool { return row.ID == id }); i >= 0 {
		return p.inputs.purposes[i], true
	}
	return ModelPurpose{}, false
}

func (c *Component) newOverridePlan(ctx context.Context) (*overridePlan, error) {
	store, ok := c.host.Store().(overrideStore)
	if !ok {
		return nil, i18n.Err("assistant-models.err_no_database")
	}
	ctx = c.withInheritanceSnapshot(c.host.WithRequestDeviceMemo(ctx))
	freshCtx, err := c.withFreshManagedSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	ctx = freshCtx
	inputs, err := c.inheritanceInputs(ctx)
	if err != nil {
		return nil, err
	}
	plan := &overridePlan{store: store, inputs: inputs, rows: make(map[string]overrideRow), changes: make(map[string]overrideChange)}
	plan.live = c.modelEvaluator(ctx)
	plan.live.readRecord = func(id string) (ModelRecord, error) {
		row, err := plan.readRow(id)
		return row.record, err
	}
	plan.next = plan.live
	plan.next.ctx = c.withOverrideLauncherChecks(ctx)
	plan.next.readRecord = func(id string) (ModelRecord, error) {
		if change, ok := plan.changes[id]; ok {
			return change.row.record, nil
		}
		return plan.live.readRecord(id)
	}
	return plan, nil
}

func (p *overridePlan) readRow(id string) (overrideRow, error) {
	if row, ok := p.rows[id]; ok {
		return row, nil
	}
	var row overrideRow
	revision, found, err := p.store.SettingWithRevision(p.live.ctx, ModelRecordKey(id), &row.raw)
	if err != nil {
		return row, err
	}
	if found {
		if err := json.Unmarshal(row.raw, &row.record); err != nil {
			return row, err
		}
	}
	row.revision = revision
	p.rows[id] = row
	return row, nil
}

func (p *overridePlan) write() error {
	expected := make(map[string]int64, len(p.changes)+2)
	values := make(map[string]any, len(p.changes)+2)
	for id, change := range p.changes {
		key := ModelRecordKey(id)
		expected[key], values[key] = change.row.revision, change.row.raw
	}
	if p.profiles != nil {
		expected[ModelProfilesKey], values[ModelProfilesKey] = p.profiles.revision, p.profiles.value
	}
	if p.profileState != nil {
		expected[ModelProfileStateKey], values[ModelProfileStateKey] = p.profileState.revision, p.profileState.value
	}
	_, updated, err := p.store.CompareSettingsRevisions(p.live.ctx, expected, values)
	if errors.Is(err, db.ErrWriterLeaseLost) || err == nil && !updated {
		return ErrModelConflict
	}
	return err
}

func overrideEligible(p ModelPurpose) bool {
	return p.Inheritance.Kind == assistantwire.ModelInheritanceKindChild || p.Kind == "plugin"
}

func overrideScopeValid(scope assistantwire.ModelOverrideScope) bool {
	switch scope.Kind {
	case assistantwire.ModelOverrideScopeKindAll, assistantwire.ModelOverrideScopeKindPlugins:
		return scope.ID == ""
	case assistantwire.ModelOverrideScopeKindRoot:
		return assistantwire.ModelInheritanceRoot(scope.ID).Valid()
	case assistantwire.ModelOverrideScopeKindPurpose:
		return scope.ID != ""
	default:
		return false
	}
}

func overrideScopeRows(catalog inheritanceCatalog, scope assistantwire.ModelOverrideScope) []ModelPurpose {
	var rows []ModelPurpose
	for _, row := range catalog.Purposes {
		if !overrideEligible(row) {
			continue
		}
		id := assistantwire.ModelPurposeID(row.ID)
		if scope.Kind == assistantwire.ModelOverrideScopeKindPurpose {
			if scope.ID == id {
				return []ModelPurpose{row}
			}
			continue
		}
		if len(row.Inheritance.OverriddenFields) == 0 {
			continue
		}
		switch scope.Kind {
		case assistantwire.ModelOverrideScopeKindAll:
			if row.Inheritance.Kind == assistantwire.ModelInheritanceKindChild {
				rows = append(rows, row)
			}
		case assistantwire.ModelOverrideScopeKindRoot:
			if scope.ID == assistantwire.ModelPurposeID(row.Inheritance.RootID) {
				rows = append(rows, row)
			}
		case assistantwire.ModelOverrideScopeKindPlugins:
			if row.Kind == "plugin" {
				rows = append(rows, row)
			}
		}
	}
	// A selected parent has already been cleared or retained when its children are evaluated.
	slices.SortStableFunc(rows, func(a, b ModelPurpose) int { return cmp.Compare(inheritanceDepth(a), inheritanceDepth(b)) })
	return rows
}

func inheritanceDepth(p ModelPurpose) int {
	depth := 0
	for p.modelParent != "" {
		depth++
		p, _ = builtinModelPurpose(p.modelParent)
	}
	return depth
}

type overrideIncompatible struct {
	id     assistantwire.ModelPurposeID
	code   assistantwire.ModelResetReason
	reason error
}

func (e *overrideIncompatible) Error() string { return e.reason.Error() }
func (e *overrideIncompatible) Unwrap() error { return e.reason }

func (p *overridePlan) checkRetained(catalog inheritanceCatalog) error {
	c, ctx := p.next.c, p.next.ctx
	for _, row := range catalog.Purposes {
		if !overrideEligible(row) {
			continue
		}
		if _, changed := p.changes[row.ID]; changed {
			continue
		}
		proposed, err := p.next.evaluate(row, nil, nil)
		if err != nil {
			return err
		}
		if row.Effective == proposed.effective {
			continue
		}
		row.Effective = proposed.effective
		if ok, code := c.overrideCompatibility(ctx, &row, proposed.from, overrideProvider(row.Effective.Provider, p.inputs.providers)); !ok.Or(false) {
			return &overrideIncompatible{assistantwire.ModelPurposeID(row.ID), code, i18n.Err("assistant-models.reset_" + string(code))}
		}
	}
	return nil
}

func (p *overridePlan) planReset(catalog inheritanceCatalog, scope assistantwire.ModelOverrideScope) (assistantwire.ModelOverrideResetResult, error) {
	c, ctx := p.next.c, p.next.ctx
	out := assistantwire.ModelOverrideResetResult{
		Revision: catalog.OverridesRevision,
		Planned:  []assistantwire.ModelOverridePlanned{}, Applied: []assistantwire.ModelOverrideApplied{},
		Skipped: []assistantwire.ModelOverrideSkipped{}, Unchanged: []assistantwire.ModelPurposeID{},
		Counts: catalog.Counts,
	}
	rows := overrideScopeRows(catalog, scope)
	if len(rows) == 0 && scope.Kind == assistantwire.ModelOverrideScopeKindPurpose {
		if row, found := p.purpose(string(scope.ID)); found && IsTaskPurpose(row.ID) {
			// A task with no model fields is intentionally absent from the catalog.
			out.Unchanged = append(out.Unchanged, scope.ID)
			return out, nil
		}
		return out, ErrModelPurposeNotFound
	}
	for _, row := range rows {
		id := assistantwire.ModelPurposeID(row.ID)
		if len(row.Inheritance.OverriddenFields) == 0 {
			out.Unchanged = append(out.Unchanged, id)
			continue
		}
		saved := p.rows[row.ID]
		next, before, err := saved.replace(row.ID, overrideFields{})
		if err != nil {
			return out, err
		}
		proposed, err := p.next.evaluate(row, &next.record, nil)
		if err != nil {
			return out, err
		}
		if screeningPurpose(row.ID) {
			if err := c.requireUsableTriage(ctx, proposed.effective); err != nil {
				return out, err
			}
		}
		row.Override, row.Effective = next.record.Binding, proposed.effective
		reset := c.describeOverrideReset(ctx, row, proposed.from, saved.record.Role, p.inputs.providers)
		if !reset.Compatible.Or(false) || scope.Kind != assistantwire.ModelOverrideScopeKindPurpose && reset.ReasonCode == assistantwire.ModelResetReasonDesktopFallback {
			out.Skipped = append(out.Skipped, assistantwire.ModelOverrideSkipped{ID: id, Code: reset.ReasonCode, Reason: reset.Reason})
			continue
		}
		p.changes[row.ID] = overrideChange{row: next, before: before}
		out.Planned = append(out.Planned, assistantwire.ModelOverridePlanned{
			ID: id, TargetID: reset.TargetID, EffectiveResolved: reset.EffectiveResolved, ReasonCode: reset.ReasonCode, Reason: reset.Reason,
		})
	}
	if len(p.changes) != 0 {
		if err := p.checkRetained(catalog); err != nil {
			return out, err
		}
		projected, err := c.projectInheritance(p.next, p.inputs, false)
		if err != nil {
			return out, err
		}
		out.Revision, out.Counts = projected.OverridesRevision, projected.Counts
	}
	return out, nil
}
