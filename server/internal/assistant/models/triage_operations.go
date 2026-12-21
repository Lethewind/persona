package models

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Sorting's operations (docs/assistant/model-config.md "Sorting's operations"). The Inbox's grouping, rechecks,
// follow-up detection, merged titles, external routing, single-item sorting and Agent session naming used to call
// Sorting (inbox.triage) itself, so their calls were counted as one purpose. Each is now a use of its own under
// Sorting (assistantwire.TriageOperations):
//
//   - its calls are counted under its own id (model_usage.purpose, the spending cap's "purpose:<id>" source, the
//     model_usage log line), so the Settings catalog lists what each one spends;
//   - with nothing saved it follows Sorting: the same model, effort and connection, Sorting's fallbacks (they are
//     looked up by the category, ModelCategoryID) and the same global spending cap and connection holds;
//   - it keeps a record of its own, so the owner can give it another model;
//   - the ones assistantwire.PurposeCanDisable names can be switched off (PurposeDisabledKey): a call then fails at
//     once as having no model (ai.IsNotConfigured), which each caller already handles without a model, and nothing
//     is sent, counted or fed to the circuit.
//
// The legacy catalog (ModelConfigIDs) still lists Sorting alone, and adds the operations' calls to its row, so the
// apps that draw it show the same totals as before.

// PurposeDisabledKey is the setting that lists the purposes the owner switched off.
const PurposeDisabledKey = "assistant.purposes_disabled"

// ErrPurposeDisabled is what a call of a switched-off purpose fails with; it is also ai.IsNotConfigured.
var ErrPurposeDisabled = errors.New("this model use is switched off in Settings › Models")

type purposeDisabledError struct{}

func (purposeDisabledError) Error() string { return ErrPurposeDisabled.Error() }

func (purposeDisabledError) Is(target error) bool {
	return target == ErrPurposeDisabled || ai.IsNotConfigured(target)
}

// IsPurposeDisabled says whether err is a call of a purpose the owner switched off.
func IsPurposeDisabled(err error) bool { return errors.Is(err, ErrPurposeDisabled) }

// triageOperation is one of Sorting's operations in the catalog: a use with its own record under Sorting.
func triageOperation(id string) ModelPurpose {
	return inheritedModelPurpose(ModelPurpose{ID: id, Group: "group_triage", Kind: "api"}, "inbox.triage")
}

// TriageOperation says whether id is one of Sorting's operations.
func TriageOperation(id string) bool { return slices.Contains(assistantwire.TriageOperations, id) }

// inboxTriagePurpose covers Sorting's own legacy purpose and each of its Inbox operations. Drafts, translation and
// Agent naming are separate actions and do not follow the inbox triage switch.
func inboxTriagePurpose(purpose string) bool {
	return purpose == "inbox.triage" || purpose == "inbox.judge" || strings.HasPrefix(purpose, "inbox.triage.")
}

type inboxTriageCallKey struct{}

// WithInboxTriageCall marks ctx as a call of the Inbox's own model wrappers (InboxTriageModelAllowed).
func WithInboxTriageCall(ctx context.Context) context.Context {
	return context.WithValue(ctx, inboxTriageCallKey{}, true)
}

// InboxTriageModelAllowed keeps the shared legacy purpose available to todo categorization and changelog summaries;
// only the Inbox's own wrappers mark that use. The operation-specific purposes belong only to the Inbox. enabled is the
// assistant profile's inbox triage switch (inbox_triage_enabled), which the root's ModelPurposeAllowed gate reads.
func InboxTriageModelAllowed(ctx context.Context, enabled bool, purpose string) bool {
	if !inboxTriagePurpose(purpose) {
		return true
	}
	if purpose == "inbox.triage" && ctx.Value(inboxTriageCallKey{}) == nil {
		return true
	}
	return enabled
}

// disabledPurposes reads the purposes the owner switched off. A setting that cannot be read leaves every purpose on:
// a switch nobody can read must not stop the Inbox.
func (c *Component) disabledPurposes(ctx context.Context) []string {
	st := c.host.Store()
	if st == nil {
		return nil
	}
	var ids []string
	if _, err := MemoSetting(ctx, st, PurposeDisabledKey, &ids); err != nil {
		c.host.Logf("models: read %s: %v", PurposeDisabledKey, err)
		return nil
	}
	return ids
}

// PurposeDisabled says whether purpose id must not call a model. Besides the purpose's own switch, an optional host
// gate carries the assistant's background master switches. Hosts without that gate keep their existing behavior.
func (c *Component) PurposeDisabled(ctx context.Context, id string) bool {
	if assistantwire.PurposeCanDisable(id) && slices.Contains(c.disabledPurposes(ctx), id) {
		return true
	}
	gate, ok := c.host.(interface {
		ModelPurposeAllowed(context.Context, string) bool
	})
	return ok && !gate.ModelPurposeAllowed(ctx, id)
}

// switchedPurposes is ids, the purposes switched off, with id switched off or back on, sorted.
func switchedPurposes(ids []string, id string, disabled bool) []string {
	next := slices.DeleteFunc(slices.Clone(ids), func(v string) bool { return v == id })
	if disabled {
		next = append(next, id)
	}
	slices.Sort(next)
	return next
}

// writeRecordAndSwitch saves purpose id's record r, expected at revision, and switches id off or back on with it.
// Where the database can (db.DB), both are one transaction checked against the rows as they were read, so the switch
// is never saved without the record's new revision or the other way round, and two devices switching at once conflict
// as edits do. Elsewhere the record is written first, as WriteModelRecord does, then the switch. The caller holds
// models.Mu.
func (c *Component) writeRecordAndSwitch(ctx context.Context, st platform.Store, id string, revision int64, r ModelRecord, disabled bool) error {
	if disabled && !assistantwire.PurposeCanDisable(id) {
		return i18n.Err("assistant-models.err_cannot_disable")
	}
	defer evictMemoSetting(ctx, PurposeDisabledKey)
	tx, ok := st.(interface {
		SettingsWithRevisions(context.Context, map[string]any) (map[string]int64, error)
		CompareSettingsRevisions(context.Context, map[string]int64, map[string]any) (map[string]int64, bool, error)
	})
	var old ModelRecord
	var ids []string
	if !ok {
		if _, err := st.Setting(ctx, ModelRecordKey(id), &old); err != nil {
			return err
		}
		if old.Revision != revision {
			return ErrModelConflict
		}
		if err := st.PutSetting(ctx, ModelRecordKey(id), r); err != nil {
			return err
		}
		if _, err := st.Setting(ctx, PurposeDisabledKey, &ids); err != nil {
			return err
		}
		return st.PutSetting(ctx, PurposeDisabledKey, switchedPurposes(ids, id, disabled))
	}
	revs, err := tx.SettingsWithRevisions(ctx, map[string]any{ModelRecordKey(id): &old, PurposeDisabledKey: &ids})
	if err != nil {
		return err
	}
	if old.Revision != revision {
		return ErrModelConflict
	}
	values := map[string]any{ModelRecordKey(id): r}
	if next := switchedPurposes(ids, id, disabled); !slices.Equal(next, ids) {
		values[PurposeDisabledKey] = next
	}
	_, saved, err := tx.CompareSettingsRevisions(ctx, revs, values)
	if err != nil {
		return err
	}
	if !saved {
		return ErrModelConflict
	}
	return nil
}
