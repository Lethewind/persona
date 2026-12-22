package models

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ---- switching ----

// modelProfileSwitch is what applyModelProfile and rollbackModelProfile did.
type modelProfileSwitch struct {
	From, To string
	Changed  []string
}

// ModelProfileApproval is a dry-run's exact display and expected catalog
// revision. A non-nil preview makes the locked switch/rollback plan read-only.
type ModelProfileApproval struct {
	Revision       int64  `json:"-"`
	Display        string `json:"-"`
	digest, active string
}

func (a ModelProfileApproval) Digest() string { return a.digest }
func (a ModelProfileApproval) Active() string { return a.active }

// A preview records the proposal. A confirmed switch checks the same plan it will commit.
type profileSwitchCheck struct {
	preview  *ModelProfileApproval
	approved *ModelProfileApproval
}

func (check profileSwitchCheck) verify(live modelEvaluator, state ModelProfileState, revision int64, display string, purposes map[string]assistantwire.ModelBinding, launchers map[string]LauncherModels) error {
	basis, err := live.profileBindingDigest(purposes, launchers)
	if err != nil {
		return err
	}
	fresh := ModelProfileApproval{Revision: revision, Display: display, digest: bindingDigest(state.RoleRevision, basis)}
	if check.preview != nil {
		*check.preview = fresh
		return nil
	}
	if fresh != *check.approved {
		return fmt.Errorf("the model profile changed after the batch card was shown: %w: %w", approvalops.ErrStale, ErrModelProfileConflict)
	}
	return nil
}

type modelProfileDisplayChange struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

// ApplyModelProfile switches to profile id: every category it sets is checked as a save in Settings › Model
// configuration would check it, then all of it, the launcher fields, what they replace (the rollback) and the history
// are written in one transaction. Nothing is written when anything fails. A switch to the profile already in use
// that changes nothing keeps the rollback as it was.
func (c *Component) ApplyModelProfile(ctx context.Context, id string, by ProfileActor) (modelProfileSwitch, error) {
	c.models.Mu.Lock()
	sw, pushed, err := c.modelProfileSwitchLocked(ctx, id, by, nil)
	c.models.Mu.Unlock()
	if err == nil && (sw.From != sw.To || len(sw.Changed) > 0) {
		c.modelProfileSwitched(ctx, sw, pushed)
	}
	return sw, err
}

func (c *Component) modelProfileSwitchLocked(ctx context.Context, id string, by ProfileActor, check *profileSwitchCheck) (modelProfileSwitch, bool, error) {
	ctx = c.freshModelRead(ctx)
	ps, err := c.ModelProfilesLocked(ctx)
	if err != nil {
		return modelProfileSwitch{}, false, err
	}
	i := slices.IndexFunc(ps.Profiles, func(p ModelProfile) bool { return p.ID == id })
	if i < 0 {
		return modelProfileSwitch{}, false, ErrModelProfileNotFound
	}
	p := ps.Profiles[i]
	stored, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return modelProfileSwitch{}, false, err
	}
	live := c.modelEvaluator(WithManagedSnapshot(WithSettingsMemo(ctx), stored))
	snapshot := profileLauncherSnapshot(stored, p.Launchers)
	next := live.prospective(p.Purposes, snapshot)
	if p.Purposes, err = next.normalizeProfilePurposes(); err != nil {
		return modelProfileSwitch{}, false, err
	}
	next.overlay = p.Purposes
	// A live role edit can leave a historical supervise tier in the saved profile.
	if err := next.checkModelProfile(&p, customTierCount(p.Tiers), snapshot); err != nil {
		return modelProfileSwitch{}, false, err
	}
	if err := next.checkProfileTriage(live, len(p.Launchers) > 0); err != nil {
		return modelProfileSwitch{}, false, err
	}
	state, err := c.ReadModelProfileState(ctx)
	if err != nil {
		return modelProfileSwitch{}, false, err
	}
	now := time.Now().UTC()
	image := &ModelProfileImage{Profile: state.Active, At: now, Purposes: map[string]assistantwire.ModelBinding{}, Launchers: map[string]LauncherModels{}}
	writes := map[string]any{}
	sw := modelProfileSwitch{From: state.Active, To: id}
	providers := c.ModelProviders(next.ctx)
	for _, cat := range ModelCategoryIDs {
		b, ok := p.Purposes[cat]
		if !ok {
			continue
		}
		r, err := live.record(cat)
		if err != nil {
			return sw, false, err
		}
		b.ConfigDir = r.Binding.ConfigDir
		if b == r.Binding {
			continue
		}
		purpose, err := next.definition(cat)
		if err != nil {
			return sw, false, err
		}
		result, err := next.evaluate(purpose, nil, nil)
		if err != nil {
			return sw, false, err
		}
		effective := result.effective
		if b.Effort != "" && purpose.Kind == "api" {
			config, err := c.ApiConfig(next.ctx, effective)
			if err != nil {
				return sw, false, err
			}
			if !MessagesAPI(config.API) && config.API != "responses" && config.API != "chat" {
				return sw, false, i18n.Err("assistant-models.err_api_effort")
			}
		}
		if p.Purposes[cat] != (assistantwire.ModelBinding{}) {
			if purpose.Kind == "api" {
				purpose.MachineID = c.host.Settings(next.ctx).machineID
			}
			purpose.ProviderIDs = c.purposeProviderIDs(purpose, providers, snapshot, nil)
			if err := c.ValidateModel(next.ctx, purpose, effective, providers); err != nil {
				return sw, false, i18n.Err("assistant-model_profiles.err_cannot_run", i18n.Args{"purpose": purpose.Name, "error": err})
			}
		}
		before, err := live.normalizeLegacyBinding(cat, r.Binding)
		if err != nil {
			return sw, false, err
		}
		image.Purposes[cat] = before
		writes[ModelRecordKey(cat)] = ModelRecord{Revision: r.Revision + 1, Binding: b, Pool: r.Pool, Candidates: r.Candidates, Fallbacks: r.Fallbacks}
		sw.Changed = append(sw.Changed, cat)
	}
	for _, l := range stored {
		if _, ok := p.Launchers[l.Name]; ok && l.ChannelAlias != "" {
			return sw, false, errChannelAlias(l)
		}
	}
	launcherChanges := profileLauncherChangeImage(stored, snapshot, p.Launchers, image.Launchers, now)
	sw.Changed = append(sw.Changed, launcherChanges...)
	if check != nil {
		display := modelProfileApprovalDisplay("switch", "", sw, image, p.Purposes, snapshot)
		err := check.verify(live, state, ps.Revision, display, p.Purposes, p.Launchers)
		if err != nil || check.preview != nil {
			return sw, false, err
		}
	}
	if len(sw.Changed) == 0 && state.Active == id {
		return sw, false, nil
	}
	if len(launcherChanges) > 0 {
		writes[LaunchersManagedKey] = persistedLaunchers(snapshot)
	}
	state.Active, state.At, state.By = id, now, by
	state.RoleRevision++
	state.pushRollback(*image)
	state.record(ModelProfileEvent{At: now, Action: "switch", From: sw.From, To: id, By: by, Changed: sw.Changed})
	writes[ModelProfileStateKey] = state
	if err := c.putModelProfileSettings(ctx, writes); err != nil {
		return sw, false, err
	}
	return sw, len(launcherChanges) > 0, nil
}

// RollbackModelProfile undoes the most recent switch: what it replaced goes back, and the profile in use before it is
// in use again. Earlier switches stay on the bounded rollback stack so a quick A -> B -> A round trip can still be
// unwound to the pre-switch configuration; rolling back the last remaining point keeps a redo entry.
func (c *Component) RollbackModelProfile(ctx context.Context, by ProfileActor) (modelProfileSwitch, error) {
	return c.rollbackModelProfileTo(ctx, "", by)
}

// rollbackModelProfileTo rolls back atomically to targetID ("" for the latest rollback point), folding any intermediate
// rollback points so the configuration matches the state before targetID's switch.
func (c *Component) rollbackModelProfileTo(ctx context.Context, targetID string, by ProfileActor) (modelProfileSwitch, error) {
	c.models.Mu.Lock()
	sw, pushed, err := c.modelProfileRollbackLocked(ctx, targetID, by, nil)
	c.models.Mu.Unlock()
	if err == nil && (sw.From != sw.To || len(sw.Changed) > 0) {
		c.modelProfileSwitched(ctx, sw, pushed)
	}
	return sw, err
}

func (c *Component) modelProfileRollbackLocked(ctx context.Context, targetID string, by ProfileActor, check *profileSwitchCheck) (modelProfileSwitch, bool, error) {
	ctx = c.freshModelRead(ctx)
	state, err := c.ReadModelProfileState(ctx)
	if err != nil {
		return modelProfileSwitch{}, false, err
	}
	stack := state.RollbackStack()
	idx := findRollbackIndex(stack, targetID)
	if idx < 0 {
		return modelProfileSwitch{}, false, errModelProfileNoRollback
	}
	stored, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return modelProfileSwitch{}, false, err
	}
	live := c.modelEvaluator(WithManagedSnapshot(WithSettingsMemo(ctx), stored))
	prev := composeRollbackImage(stack, idx)
	snapshot := profileLauncherSnapshot(stored, prev.Launchers)
	next := live.prospective(prev.Purposes, snapshot)
	if prev.Purposes, err = next.normalizeProfilePurposes(); err != nil {
		return modelProfileSwitch{}, false, err
	}
	next.overlay = prev.Purposes
	if err := next.checkProfileTriage(live, len(prev.Launchers) > 0); err != nil {
		return modelProfileSwitch{}, false, err
	}
	for name := range prev.Launchers {
		if !slices.ContainsFunc(stored, func(l StoredLauncher) bool { return l.Name == name }) {
			return modelProfileSwitch{}, false, i18n.Err("assistant-model_profiles.err_launcher_missing", i18n.Args{"launcher": name})
		}
	}
	var providers []ModelProvider
	for _, b := range prev.Purposes {
		name, ok := strings.CutPrefix(b.Provider, "launcher.")
		if !ok {
			continue
		}
		if providers == nil {
			providers = c.ModelProviders(next.ctx)
		}
		if !slices.ContainsFunc(providers, func(p ModelProvider) bool { return p.ID == b.Provider }) {
			return modelProfileSwitch{}, false, i18n.Err("assistant-model_profiles.err_launcher_missing", i18n.Args{"launcher": name})
		}
	}
	now := time.Now().UTC()
	sw := modelProfileSwitch{From: state.Active, To: prev.Profile}
	undo := &ModelProfileImage{Profile: state.Active, At: now, Purposes: map[string]assistantwire.ModelBinding{}, Launchers: map[string]LauncherModels{}}
	writes := map[string]any{}
	for _, cat := range ModelCategoryIDs {
		b, ok := prev.Purposes[cat]
		if !ok {
			continue
		}
		// Restore model choices while preserving the new conversations' profile selected since the switch.
		r, err := live.record(cat)
		if err != nil {
			return sw, false, err
		}
		b.ConfigDir = r.Binding.ConfigDir
		liveNormalized, err := live.normalizeLegacyBinding(cat, r.Binding)
		if err != nil {
			return sw, false, err
		}
		if b == liveNormalized {
			continue
		}
		undo.Purposes[cat] = liveNormalized
		writes[ModelRecordKey(cat)] = ModelRecord{Revision: r.Revision + 1, Binding: b, Pool: r.Pool, Candidates: r.Candidates, Fallbacks: r.Fallbacks}
		sw.Changed = append(sw.Changed, cat)
	}
	launcherChanges := profileLauncherChangeImage(stored, snapshot, prev.Launchers, undo.Launchers, now)
	sw.Changed = append(sw.Changed, launcherChanges...)
	if len(launcherChanges) > 0 {
		writes[LaunchersManagedKey] = persistedLaunchers(snapshot)
	}
	if check != nil {
		ps, err := c.ModelProfilesLocked(ctx)
		if err != nil {
			return sw, false, err
		}
		display := modelProfileApprovalDisplay("rollback", rollbackEntryID(stack[idx]), sw, undo, prev.Purposes, snapshot)
		err = check.verify(live, state, ps.Revision, display, prev.Purposes, prev.Launchers)
		if err != nil || check.preview != nil {
			return sw, false, err
		}
	}
	if len(sw.Changed) == 0 && state.Active == prev.Profile {
		return sw, false, nil
	}
	state.Active, state.At, state.By = prev.Profile, now, by
	state.RoleRevision++
	if remaining := slices.Clone(stack[:idx]); len(remaining) > 0 {
		state.SetRollbacks(remaining)
	} else {
		undo.Redo = !prev.Redo
		undo.ID = state.nextRollbackID()
		state.SetRollbacks([]ModelProfileImage{*undo})
	}
	state.record(ModelProfileEvent{At: now, Action: "rollback", From: sw.From, To: sw.To, By: by, Changed: sw.Changed})
	writes[ModelProfileStateKey] = state
	if err := c.putModelProfileSettings(ctx, writes); err != nil {
		return sw, false, err
	}
	return sw, len(launcherChanges) > 0, nil
}

// profileLauncherChangeImage records the sparse pre-image in the profile's stable order and stamps the snapshot
// that will be written. The snapshot and the live list have the same membership.
func profileLauncherChangeImage(live, next []StoredLauncher, fields, before map[string]LauncherModels, now time.Time) []string {
	var changes []string
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		i := slices.IndexFunc(live, func(l StoredLauncher) bool { return l.Name == name })
		if i < 0 {
			continue
		}
		var prior LauncherModels
		set := fields[name]
		after := LauncherModelFields(&set, &next[i].ManagedLauncher)
		for k, f := range LauncherModelFields(&prior, &live[i].ManagedLauncher) {
			if *f.Launcher != *after[k].Launcher {
				*f.Set = ProfileValue(*f.Launcher)
				changes = append(changes, name+"."+f.Name)
			}
		}
		if prior != (LauncherModels{}) {
			before[name] = prior
			next[i].Updated = now
		}
	}
	return changes
}

func modelProfileApprovalDisplay(action, rollbackID string, sw modelProfileSwitch, before *ModelProfileImage, afterPurposes map[string]assistantwire.ModelBinding, stored []StoredLauncher) string {
	changes := make([]modelProfileDisplayChange, 0, len(sw.Changed))
	for _, field := range sw.Changed {
		afterBinding, afterPurpose := afterPurposes[field]
		beforeBinding, beforePurpose := before.Purposes[field]
		if afterPurpose || beforePurpose {
			var a, b any
			if beforePurpose {
				beforeBinding.ConfigDir = ""
				a = beforeBinding
			}
			if afterPurpose {
				afterBinding.ConfigDir = ""
				b = afterBinding
			}
			changes = append(changes, modelProfileDisplayChange{Field: field, Before: a, After: b})
			continue
		}
		dot := strings.LastIndex(field, ".")
		if dot < 0 {
			continue
		}
		name, launcherField := field[:dot], field[dot+1:]
		var after LauncherModels
		if i := slices.IndexFunc(stored, func(l StoredLauncher) bool { return l.Name == name }); i >= 0 {
			for _, f := range LauncherModelFields(&after, &stored[i].ManagedLauncher) {
				*f.Set = ProfileValue(*f.Launcher)
			}
		}
		changes = append(changes, modelProfileDisplayChange{Field: field,
			Before: modelProfileLauncherValue(before.Launchers[name], launcherField),
			After:  modelProfileLauncherValue(after, launcherField)})
	}
	raw, _ := json.Marshal(struct {
		Action     string                      `json:"action"`
		From       string                      `json:"from"`
		To         string                      `json:"to"`
		RollbackID string                      `json:"rollback_id,omitempty"`
		Changes    []modelProfileDisplayChange `json:"changes"`
	}{Action: action, From: sw.From, To: sw.To, RollbackID: rollbackID, Changes: changes})
	return string(raw)
}

func modelProfileLauncherValue(models LauncherModels, field string) any {
	for _, f := range LauncherModelFields(&models, nil) {
		if f.Name == field && *f.Set != nil {
			return **f.Set
		}
	}
	return nil
}

func (c *Component) PrepareModelProfileSwitch(ctx context.Context, id string) (ModelProfileApproval, error) {
	var approval ModelProfileApproval
	if strings.TrimSpace(id) == "" {
		return approval, fmt.Errorf("id is required; use model_profiles_list")
	}
	c.models.Mu.Lock()
	_, _, err := c.modelProfileSwitchLocked(ctx, id, ProfileActor{Kind: "assistant"}, &profileSwitchCheck{preview: &approval})
	c.models.Mu.Unlock()
	return approval, err
}

func (c *Component) PrepareModelProfileRollback(ctx context.Context) (ModelProfileApproval, error) {
	var approval ModelProfileApproval
	c.models.Mu.Lock()
	_, _, err := c.modelProfileRollbackLocked(ctx, "", ProfileActor{Kind: "assistant"}, &profileSwitchCheck{preview: &approval})
	c.models.Mu.Unlock()
	return approval, err
}

func (c *Component) ApplyApprovedModelProfileSwitch(ctx context.Context, id string, by ProfileActor, revision *int64, display, digest string) (modelProfileSwitch, error) {
	if revision == nil {
		return modelProfileSwitch{}, approvalops.ErrStale
	}
	check := &profileSwitchCheck{approved: &ModelProfileApproval{Revision: *revision, Display: display, digest: digest}}
	c.models.Mu.Lock()
	sw, pushed, err := c.modelProfileSwitchLocked(ctx, id, by, check)
	c.models.Mu.Unlock()
	if err == nil && (sw.From != sw.To || len(sw.Changed) > 0) {
		c.modelProfileSwitched(ctx, sw, pushed)
	}
	return sw, err
}

func (c *Component) ApplyApprovedModelProfileRollback(ctx context.Context, by ProfileActor, revision *int64, display, digest string) (modelProfileSwitch, error) {
	if revision == nil {
		return modelProfileSwitch{}, approvalops.ErrStale
	}
	check := &profileSwitchCheck{approved: &ModelProfileApproval{Revision: *revision, Display: display, digest: digest}}
	c.models.Mu.Lock()
	sw, pushed, err := c.modelProfileRollbackLocked(ctx, "", by, check)
	c.models.Mu.Unlock()
	if err == nil && (sw.From != sw.To || len(sw.Changed) > 0) {
		c.modelProfileSwitched(ctx, sw, pushed)
	}
	return sw, err
}

// modelProfileSwitched tells everyone after a switch or rollback: the nodes get the launchers (when their fields
// changed), the next message to the assistant a new snapshot, the apps an event.
func (c *Component) modelProfileSwitched(ctx context.Context, sw modelProfileSwitch, launchers bool) {
	if launchers {
		c.PushManaged(context.WithoutCancel(ctx), "")
	}
	c.host.ProfileChanged(ctx)
	c.ProfileEvent(ctx, sw.To)
}

// ProfileEvent tells the apps the profiles changed (a switch, a rollback, an edit): they read them again.
func (c *Component) ProfileEvent(ctx context.Context, active string) {
	c.host.Event(ctx, map[string]any{"type": "model_profile", "active": active})
}
