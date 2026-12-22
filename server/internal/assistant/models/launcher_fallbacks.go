package models

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// Ordered backup model chains for kind=launcher purposes.
//
// Each editable launcher purpose (assistant, agent.new, inbox.agent, lark.agent, larkx.guest,
// meeting.room, review.code, assistant.main, assistant.supervise, owner_words.progress, task.*)
// may optionally store an ordered list of backup (provider, model, effort) bindings on its
// ModelRecord.Fallbacks. When unset (the default), runtime resolution is unchanged.
//
// Inheritance rules:
//   - A shared read-only purpose (schedule, whose recordOwner is assistant) uses its owner's
//     record and therefore its backup chain.
//   - An editable child purpose with its own non-empty Fallbacks uses its own chain.
//   - An editable child purpose that explicitly overrides its primary model binding (provider,
//     model, effort, or orchestrator) without setting Fallbacks stays scoped to its own binding
//     and does NOT inherit the parent's backup chain.
//   - An editable child purpose with no model override and no Fallbacks inherits its parent's
//     ordered backup chain, filtering each candidate through the child's own compatibility rules
//     at execution time.

// FallbackList returns a copy of r's configured launcher backup chain (nil when unset).
func (r ModelRecord) FallbackList() []assistantwire.PurposeFallbackBinding {
	if r.Fallbacks == nil || len(*r.Fallbacks) == 0 {
		return nil
	}
	return slices.Clone(*r.Fallbacks)
}

func cloneFallbackSlicePtr(list []assistantwire.PurposeFallbackBinding) *[]assistantwire.PurposeFallbackBinding {
	if len(list) == 0 {
		return nil
	}
	cp := slices.Clone(list)
	return &cp
}

func (c *Component) hostLogf() func(string, ...any) {
	if c == nil || c.host == nil {
		return nil
	}
	return c.host.Logf
}

// launcherFallbackPurpose reports whether p owns an editable ordered backup model chain.
func launcherFallbackPurpose(p ModelPurpose) bool {
	return p.Kind == "launcher" && p.recordOwner == ""
}

// visibleLauncherFallbacks filters out backup entries referencing launchers hidden in ctx
// (honoring WithUnhidden). Empty results return nil so omitempty omits the wire field.
func (c *Component) visibleLauncherFallbacks(ctx context.Context, list []assistantwire.PurposeFallbackBinding) []assistantwire.PurposeFallbackBinding {
	if len(list) == 0 {
		return nil
	}
	hidden := c.HiddenLaunchers(ctx)
	var out []assistantwire.PurposeFallbackBinding
	for _, item := range list {
		if name, ok := strings.CutPrefix(strings.TrimSpace(item.Provider), "launcher."); ok && name != "" {
			if slices.Contains(hidden, name) {
				continue
			}
		}
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

type launcherFallbackTuple struct {
	provider string
	model    string
	effort   string
}

func makeLauncherFallbackTuple(provider, model, effort string) launcherFallbackTuple {
	return launcherFallbackTuple{
		provider: provider,
		model:    strings.ToLower(model),
		effort:   effort,
	}
}

func launcherFallbackLabel(provider, model string) string {
	if model == "" {
		return provider
	}
	return provider + "/" + model
}

func validLauncherFallbackString(s string, allowEmpty bool) bool {
	if s == "" {
		return allowEmpty
	}
	return strings.TrimSpace(s) == s && !strings.ContainsAny(s, "\r\n\x00") && len(s) <= 512
}

func withAddedUnhidden(ctx context.Context, name string) context.Context {
	if name == "" {
		return ctx
	}
	existing, _ := ctx.Value(unhiddenKey{}).([]string)
	if slices.Contains(existing, name) {
		return ctx
	}
	merged := append(slices.Clone(existing), name)
	return WithUnhidden(ctx, merged...)
}

func isFallbackCompositeProvider(providerID string, providers []ModelProvider, stored []StoredLauncher) bool {
	for _, pv := range providers {
		if pv.ID == providerID {
			return pv.Kind == proto.KindFallback
		}
	}
	if name, ok := strings.CutPrefix(strings.TrimSpace(providerID), "launcher."); ok && name != "" {
		for _, l := range stored {
			if l.Name == name {
				return l.Kind == proto.KindFallback
			}
		}
	}
	return false
}

// reconcileSparseLauncherFallbacks keeps persisted launcher fallbacks consistent when a sparse
// PATCH/PUT updates only the primary binding without sending "fallbacks":
//   - Clearing an opt-in purpose's primary (e.g. disabling review.code) clears dead fallbacks.
//   - Switching primary to a composite kind="fallback" provider clears shadowed fallbacks.
//   - Switching primary onto an existing backup entry removes the duplicate so GET -> PUT stays valid.
func (c *Component) reconcileSparseLauncherFallbacks(ctx context.Context, id string, effective assistantwire.ModelBinding, providers []ModelProvider) ([]assistantwire.PurposeFallbackBinding, bool) {
	oldRec, err := c.ModelRecord(ctx, id)
	if err != nil {
		return nil, false
	}
	oldList := oldRec.FallbackList()
	if len(oldList) == 0 {
		return nil, false
	}
	if strings.TrimSpace(effective.Provider) == "" {
		return nil, true
	}
	stored := c.StoredLaunchers(ctx)
	if isFallbackCompositeProvider(effective.Provider, providers, stored) {
		return nil, true
	}
	providerByID := make(map[string]ModelProvider, len(providers))
	for _, v := range providers {
		providerByID[v.ID] = v
	}
	primaryTuples := map[launcherFallbackTuple]bool{
		makeLauncherFallbackTuple(effective.Provider, effective.Model, effective.Effort): true,
	}
	if effective.Model == "" {
		if pv, ok := providerByID[effective.Provider]; ok && pv.Model != "" {
			primaryTuples[makeLauncherFallbackTuple(effective.Provider, pv.Model, effective.Effort)] = true
		}
	}
	filtered := make([]assistantwire.PurposeFallbackBinding, 0, len(oldList))
	for _, fb := range oldList {
		if primaryTuples[makeLauncherFallbackTuple(fb.Provider, fb.Model, fb.Effort)] {
			continue
		}
		if fb.Model == "" {
			if pv, ok := providerByID[fb.Provider]; ok && pv.Model != "" &&
				primaryTuples[makeLauncherFallbackTuple(fb.Provider, pv.Model, fb.Effort)] {
				continue
			}
		}
		filtered = append(filtered, fb)
	}
	if len(filtered) == len(oldList) {
		return nil, false
	}
	return filtered, true
}

// patchLauncherFallbacks decodes and fail-closed validates a launcher purpose's Fallbacks patch
// against the post-edit effective binding. null or [] clears the backup chain.
func (c *Component) patchLauncherFallbacks(ctx context.Context, p ModelPurpose, effective assistantwire.ModelBinding, providers []ModelProvider, raw json.RawMessage) ([]assistantwire.PurposeFallbackBinding, error) {
	if !launcherFallbackPurpose(p) {
		return nil, i18n.Err("assistant-models.err_field_invalid")
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	var in []assistantwire.PurposeFallbackBinding
	if err := dec.Decode(&in); err != nil {
		return nil, i18n.Err("assistant-models.err_field_type")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, i18n.Err("assistant-models.err_field_type")
	}
	if len(in) == 0 {
		return nil, nil
	}
	if len(in) > maxPurposeFallbacks {
		return nil, i18n.Err("assistant-models_launchers.err_fallback_targets_limit", i18n.Args{"max": maxPurposeFallbacks})
	}
	if strings.TrimSpace(effective.Provider) == "" {
		return nil, i18n.Err("assistant-models.err_provider_missing")
	}

	hidden := c.HiddenLaunchers(ctx)
	stored := c.StoredLaunchers(ctx)
	providerByID := make(map[string]ModelProvider, len(providers))
	for _, v := range providers {
		providerByID[v.ID] = v
	}
	if isFallbackCompositeProvider(effective.Provider, providers, stored) {
		return nil, i18n.Err("assistant-models.err_field_invalid")
	}

	seen := map[launcherFallbackTuple]bool{}
	seen[makeLauncherFallbackTuple(effective.Provider, effective.Model, effective.Effort)] = true
	if effective.Model == "" {
		if pv, ok := providerByID[effective.Provider]; ok && pv.Model != "" {
			seen[makeLauncherFallbackTuple(effective.Provider, pv.Model, effective.Effort)] = true
		}
	}

	out := make([]assistantwire.PurposeFallbackBinding, 0, len(in))
	for _, entry := range in {
		if !validLauncherFallbackString(entry.Provider, false) ||
			!validLauncherFallbackString(entry.Model, true) ||
			!validLauncherFallbackString(entry.Effort, true) {
			return nil, i18n.Err("assistant-models.err_field_invalid")
		}
		name, isLauncher := strings.CutPrefix(entry.Provider, "launcher.")
		if !isLauncher || name == "" {
			if _, known := providerByID[entry.Provider]; known {
				return nil, purposeUnsupportedError(p.ID)
			}
			return nil, i18n.Err("assistant-models.err_provider_missing")
		}
		b := assistantwire.ModelBinding{
			Provider: entry.Provider,
			Model:    entry.Model,
			Effort:   entry.Effort,
		}
		if err := checkExternalPurpose(b); err != nil {
			return nil, err
		}
		if slices.Contains(hidden, name) {
			return nil, i18n.Err("assistant-models.err_provider_missing")
		}
		var managedEntry *StoredLauncher
		for i := range stored {
			if stored[i].Name == name {
				managedEntry = &stored[i]
				break
			}
		}
		if managedEntry != nil {
			if managedEntry.Kind == proto.KindFallback || (managedEntry.Kind == "api" && !MessagesAPI(managedEntry.API)) {
				return nil, purposeUnsupportedError(p.ID)
			}
			if _, unlisted := UnlistedGatewayModel(*managedEntry, entry.Model); unlisted {
				return nil, i18n.Err("assistant-models.err_field_invalid")
			}
		}
		if pv, ok := providerByID[entry.Provider]; ok {
			if pv.Kind == proto.KindFallback || pv.Kind == "plugin" || (pv.Kind == "api" && !MessagesAPI(pv.API)) {
				return nil, purposeUnsupportedError(p.ID)
			}
			check := p
			check.Effective = b
			if !slices.Contains(p.ProviderIDs, entry.Provider) && !c.purposeMachineOffers(ctx, check) {
				if p.MachineID != "" && len(pv.Machines) > 0 && !slices.Contains(pv.Machines, p.MachineID) && c.purposeProviderTypeCompatible(p, pv, stored) {
					return nil, i18n.Err("assistant-models.err_launcher_not_on_machine")
				}
				return nil, purposeUnsupportedError(p.ID)
			}
		}
		if err := CheckModelID(entry.Model); err != nil {
			return nil, err
		}
		if err := c.ValidateModel(ctx, p, b, providers); err != nil {
			return nil, err
		}

		rawTuple := makeLauncherFallbackTuple(entry.Provider, entry.Model, entry.Effort)
		if seen[rawTuple] {
			return nil, i18n.Err("assistant-models_launchers.err_fallback_duplicate", i18n.Args{
				"target": launcherFallbackLabel(entry.Provider, entry.Model),
			})
		}
		seen[rawTuple] = true
		if entry.Model == "" {
			if pv, ok := providerByID[entry.Provider]; ok && pv.Model != "" {
				canonTuple := makeLauncherFallbackTuple(entry.Provider, pv.Model, entry.Effort)
				if seen[canonTuple] {
					return nil, i18n.Err("assistant-models_launchers.err_fallback_duplicate", i18n.Args{
						"target": launcherFallbackLabel(entry.Provider, pv.Model),
					})
				}
				seen[canonTuple] = true
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

// launcherFallbackChain returns the ordered, visible backup bindings applicable to launcher purpose p.
func (c *Component) launcherFallbackChain(ctx context.Context, p ModelPurpose, evalRecord ModelRecord) []assistantwire.PurposeFallbackBinding {
	if p.Kind != "launcher" {
		return nil
	}
	if list := evalRecord.FallbackList(); len(list) > 0 {
		return c.visibleLauncherFallbacks(ctx, list)
	}
	if p.recordOwner != "" {
		// Shared purpose: evalRecord is already the owner's record.
		return nil
	}
	if len(modelOverrideFields(evalRecord.Binding)) > 0 || evalRecord.Pool != "" {
		// Child explicitly configured its own model binding or execution pool without backups; stay scoped.
		return nil
	}
	visited := []string{p.ID}
	cur := p
	for cur.modelParent != "" {
		parentID := cur.modelParent
		if slices.Contains(visited, parentID) {
			break
		}
		visited = append(visited, parentID)
		parentDef, ok := builtinModelPurpose(parentID)
		if !ok {
			var err error
			if parentDef, err = c.ModelPurposeDef(ctx, parentID); err != nil {
				break
			}
		}
		if parentDef.Kind != "launcher" {
			break
		}
		parentRec, err := c.ModelRecord(ctx, ModelRecordID(parentDef))
		if err != nil {
			break
		}
		if list := parentRec.FallbackList(); len(list) > 0 {
			return c.visibleLauncherFallbacks(ctx, list)
		}
		if len(modelOverrideFields(parentRec.Binding)) > 0 || parentRec.Pool != "" {
			break
		}
		cur = parentDef
	}
	return nil
}

// LauncherCandidates returns the ordered, read-only candidate chain [primary, backups...] for purpose id
// without mutating any circuit or probe state, applying child-purpose compatibility filtering to backups.
// Empty backup chains return [primary].
func (c *Component) LauncherCandidates(ctx context.Context, id string) ([]assistantwire.ModelBinding, error) {
	p, err := c.ModelPurposeDef(ctx, id)
	if err != nil {
		return nil, err
	}
	if m := poolMachine(ctx); m != "" {
		p.MachineID = m
	}
	primary, evalRecord, err := c.resolveModelRecord(ctx, id, nil)
	if err != nil {
		return nil, err
	}
	if p.Kind != "launcher" {
		return []assistantwire.ModelBinding{primary}, nil
	}
	backups := c.launcherFallbackChain(ctx, p, evalRecord)
	if len(backups) == 0 {
		return []assistantwire.ModelBinding{primary}, nil
	}
	providers := c.ModelProviders(ctx)
	candidates := c.buildLauncherCandidateBindings(ctx, p, primary, backups, providers)
	if len(candidates) <= 1 {
		return candidates, nil
	}
	stored := c.StoredLaunchers(ctx)
	hidden := c.HiddenLaunchers(ctx)
	machine := cmp.Or(p.MachineID, poolMachine(ctx))
	var here []proto.Launcher
	hereKnown := false
	if machine != "" {
		here, hereKnown = c.LaunchersHere(ctx, machine)
	}
	var roomHere []assistantwire.ConfiguredLauncher
	if p.ID == kb.PurposeMeetingRoom && machine != "" {
		roomHere = c.roomLaunchers(ctx, machine, "", false)
	}
	out := make([]assistantwire.ModelBinding, 0, len(candidates))
	out = append(out, candidates[0])
	for i := 1; i < len(candidates); i++ {
		if _, ok := c.launcherCandidateEligible(ctx, p, candidates[i], i, providers, stored, hidden, machine, here, hereKnown, roomHere); ok {
			out = append(out, candidates[i])
		}
	}
	return out, nil
}

// launcherPurposeFallbacksMap returns configured visible launcher backup chains for GET /api/v1/model-config/health.
func (c *Component) launcherPurposeFallbacksMap(ctx context.Context, purposeFilter string) map[string][]assistantwire.PurposeFallbackBinding {
	out := map[string][]assistantwire.PurposeFallbackBinding{}
	add := func(id string) {
		p, ok := builtinModelPurpose(id)
		if !ok {
			var err error
			if p, err = c.ModelPurposeDef(ctx, id); err != nil {
				return
			}
		}
		if p.Kind != "launcher" {
			return
		}
		rec, err := c.ModelRecord(ctx, ModelRecordID(p))
		if err != nil {
			return
		}
		list := rec.FallbackList()
		if len(list) == 0 {
			return
		}
		if visible := c.visibleLauncherFallbacks(ctx, list); len(visible) > 0 {
			out[id] = visible
		}
	}
	if purposeFilter != "" {
		add(purposeFilter)
		if cat := ModelCategoryID(purposeFilter); cat != "" && cat != purposeFilter {
			add(cat)
		}
		return out
	}
	for _, mp := range ModelPurposes {
		if launcherFallbackPurpose(mp) {
			add(mp.ID)
		}
	}
	return out
}

func (c *Component) buildLauncherCandidateBindings(ctx context.Context, p ModelPurpose, primary assistantwire.ModelBinding, backups []assistantwire.PurposeFallbackBinding, providers []ModelProvider) []assistantwire.ModelBinding {
	out := make([]assistantwire.ModelBinding, 0, 1+len(backups))
	out = append(out, primary)
	seen := map[launcherFallbackTuple]bool{
		makeLauncherFallbackTuple(primary.Provider, primary.Model, primary.Effort): true,
	}
	providerByID := make(map[string]ModelProvider, len(providers))
	for _, v := range providers {
		providerByID[v.ID] = v
	}
	for _, fb := range backups {
		if fb.Provider == "" {
			continue
		}
		tuple := makeLauncherFallbackTuple(fb.Provider, fb.Model, fb.Effort)
		if seen[tuple] {
			continue
		}
		seen[tuple] = true
		cand := assistantwire.ModelBinding{
			Provider:  fb.Provider,
			Model:     fb.Model,
			Effort:    fb.Effort,
			ConfigDir: primary.ConfigDir,
		}
		if primary.PermissionMode != "" {
			if name, ok := strings.CutPrefix(fb.Provider, "launcher."); ok && name != "" {
				var pv *ModelProvider
				if v, exists := providerByID[fb.Provider]; exists {
					vCopy := v
					pv = &vCopy
				}
				agent, listed := c.launcherPermissionModeDetails(ctx, p.MachineID, name, pv)
				if PermissionModeSupportedForPurpose(p.ID, agent, listed, primary.PermissionMode) {
					cand.PermissionMode = primary.PermissionMode
				}
			}
		}
		out = append(out, cand)
	}
	return out
}

// launcherHealthBlocksModel reports whether a machine LauncherHealth record should block candModel
// on launcher, taking into account single-model ErrKindUpstream isolation, half-open probe admission,
// and post-recovery precedence.
func (c *Component) launcherHealthBlocksModel(ctx context.Context, machine, launcher, candModel string, lh LauncherHealth, isProbe bool, recoveredAt time.Time) (blocked, transient bool, until time.Time) {
	if lh.Kind == ErrKindUpstream {
		if isProbe {
			return false, false, time.Time{}
		}
		if !recoveredAt.IsZero() && !lh.CheckedAt.After(recoveredAt) {
			return false, false, time.Time{}
		}
		if lh.Model != "" && candModel != "" {
			if !proto.SameLauncherModel(lh.Model, candModel) &&
				!modelsMatch(candModel, lh.Model, c.LauncherModelAliases(ctx, machine, launcher, candModel), c.LauncherModelAliases(ctx, machine, launcher, lh.Model)) {
				return false, false, time.Time{}
			}
		}
		return true, true, time.Time{}
	}
	if lh.Kind == ErrKindUsageLimit {
		reset, _ := lh.LimitReset()
		return true, true, reset
	}
	return true, false, time.Time{}
}

type launcherBackupSelection struct {
	probeKey      PurposeHealthKey
	probeToken    uint64
	probeDue      bool
	primaryKey    PurposeHealthKey
	fallbackLabel string
	committed     bool
}

func (c *Component) launcherCandidateEligible(
	ctx context.Context,
	p ModelPurpose,
	cand assistantwire.ModelBinding,
	idx int,
	providers []ModelProvider,
	stored []StoredLauncher,
	hidden []string,
	machine string,
	here []proto.Launcher,
	hereKnown bool,
	roomHere []assistantwire.ConfiguredLauncher,
) (string, bool) {
	ln, isL := strings.CutPrefix(strings.TrimSpace(cand.Provider), "launcher.")
	if !isL || ln == "" || proto.IsExternalLauncher(ln) {
		return "", false
	}
	if idx > 0 && slices.Contains(hidden, ln) {
		return "", false
	}
	var managedEntry *StoredLauncher
	for i := range stored {
		if stored[i].Name == ln {
			managedEntry = &stored[i]
			break
		}
	}
	if managedEntry != nil {
		if managedEntry.Kind == proto.KindFallback || (managedEntry.Kind == "api" && !MessagesAPI(managedEntry.API)) {
			return "", false
		}
		if _, unlisted := UnlistedGatewayModel(*managedEntry, cand.Model); unlisted {
			return "", false
		}
		if machine != "" && !c.UsableOn(ctx, *managedEntry, machine) {
			return "", false
		}
	}
	sub, found := lookupFallbackSubProvider(cand.Provider, providers, stored)
	if found {
		if sub.Kind == proto.KindFallback || sub.Kind == "plugin" || (sub.Kind == "api" && !MessagesAPI(sub.API)) {
			return "", false
		}
		if p.ID == kb.PurposeMeetingRoom {
			rm, ok, isolated := onRoomMachine(sub, stored, roomHere)
			if !ok {
				return "", false
			}
			if isolated {
				rm.guestMachines = []string{cmp.Or(machine, "_")}
				rm.Agent = ""
			}
			sub = rm
		}
		if !c.ModelProviderCompatible(p, sub, stored) {
			return "", false
		}
	} else if !hereKnown && managedEntry == nil {
		// Without live inventory or a known provider entry, keep primary (idx == 0) eligible
		// to avoid dropping legacy/default bindings, while skipping unknown backups.
		if idx > 0 {
			return "", false
		}
	}
	if hereKnown && !(managedEntry != nil && managedEntry.Kind == "api" && MessagesAPI(managedEntry.API)) {
		hIdx := slices.IndexFunc(here, func(l proto.Launcher) bool { return l.Name == ln })
		if hIdx < 0 {
			return "", false
		}
		target := here[hIdx]
		cfgL := assistantwire.ConfiguredLauncher{
			Launcher:  target,
			AgentType: cmp.Or(sub.Agent, viewAgent(LauncherView{Name: target.Name, Agent: target.Agent})),
		}
		if !c.ModelLauncherCompatible(p, cfgL, stored) {
			return "", false
		}
	}
	return ln, true
}

// selectLauncherBackupCandidate walks [primary, backups...] for launcher purpose p:
//   - Selects the first eligible, healthy candidate in configured order (or admits a single bounded
//     half-open recovery probe once a candidate's short cooldown expires).
//   - When claimProbe is false, peeks without mutating circuit/probe state or fallback counters so
//     read-only callers (InboxSessionEngineCompatible, DefaultLeavesProfile) never leak probes.
//   - When pinProvider is non-empty, only considers candidates matching pinProvider so a committed
//     Default.resolve() provider never silently drifts across engine or private-profile boundaries.
//   - Tracks per-(purpose, provider, model) cooldowns independently so an unhealthy model does not
//     poison another healthy model on the same launcher or a healthy backup launcher.
//   - On all-cooldown exhaustion, degrades safely to the eligible candidate whose cooldown expires
//     soonest (tie-breaking by least-recently-failed, then configured order), never returning an
//     empty binding.
func (c *Component) selectLauncherBackupCandidate(ctx context.Context, p ModelPurpose, primary assistantwire.ModelBinding, backups []assistantwire.PurposeFallbackBinding, claimProbe bool, pinProvider string) (assistantwire.ModelBinding, launcherBackupSelection) {
	if len(backups) == 0 || primary.Provider == "" {
		return primary, launcherBackupSelection{}
	}
	providers := c.ModelProviders(ctx)
	candidates := c.buildLauncherCandidateBindings(ctx, p, primary, backups, providers)
	if len(candidates) <= 1 {
		return primary, launcherBackupSelection{}
	}

	stored := c.StoredLaunchers(ctx)
	hidden := c.HiddenLaunchers(ctx)
	machine := cmp.Or(p.MachineID, poolMachine(ctx))
	p.MachineID = machine
	var here []proto.Launcher
	hereKnown := false
	if machine != "" {
		here, hereKnown = c.LaunchersHere(ctx, machine)
	}
	var roomHere []assistantwire.ConfiguredLauncher
	if p.ID == kb.PurposeMeetingRoom && machine != "" {
		roomHere = c.roomLaunchers(ctx, machine, "", false)
	}
	// Preserve #4659: hiding a launcher removes it from pickers and backups, never breaking an
	// already-configured healthy primary. Evaluate primary availability with primaryName unhidden.
	primaryCtx := ctx
	primaryProviders := providers
	primaryHere, primaryHereKnown := here, hereKnown
	if primaryName, ok := strings.CutPrefix(strings.TrimSpace(primary.Provider), "launcher."); ok && primaryName != "" && slices.Contains(hidden, primaryName) {
		primaryCtx = withAddedUnhidden(ctx, primaryName)
		primaryProviders = c.ModelProviders(primaryCtx)
		if machine != "" {
			primaryHere, primaryHereKnown = c.LaunchersHere(primaryCtx, machine)
		}
	}
	now := c.purposeHealth.clock()

	type degradedCandidate struct {
		idx          int
		binding      assistantwire.ModelBinding
		hardUnusable bool
		openUntil    time.Time
		lastFailedAt time.Time
	}
	var degraded []degradedCandidate
	primaryKey := PurposeHealthKey{Purpose: p.ID, Provider: primary.Provider, Model: primary.Model}

	for i, cand := range candidates {
		if pinProvider != "" && cand.Provider != pinProvider {
			continue
		}
		candCtx, candProviders, candHere, candHereKnown := ctx, providers, here, hereKnown
		if i == 0 {
			candCtx, candProviders, candHere, candHereKnown = primaryCtx, primaryProviders, primaryHere, primaryHereKnown
		}
		ln, ok := c.launcherCandidateEligible(candCtx, p, cand, i, candProviders, stored, hidden, machine, candHere, candHereKnown, roomHere)
		if !ok {
			continue
		}
		// Any empty-model candidate (primary OR backup) excludes explicit models of other candidates
		// sharing the same provider so one model's failure never poisons an empty-model sibling.
		var excl []string
		if cand.Model == "" {
			for j, other := range candidates {
				if j != i && other.Provider == cand.Provider && other.Model != "" {
					excl = append(excl, other.Model)
				}
			}
		}
		decision, probeToken, key, recoveredAt, openUntil, lastFailedAt := c.purposeHealth.acquireLauncher(p.ID, cand.Provider, cand.Model, excl, claimProbe)
		if i == 0 {
			primaryKey = key
		}
		if provRec := c.purposeHealth.ProviderRecoveredAt(cand.Provider, cand.Model); provRec.After(recoveredAt) {
			recoveredAt = provRec
		}
		isProbe := decision == PurposeRouteProbe

		// Check terminal cooldown, machine launcher health, quota, and capacity cooldown.
		localBlocked := false
		hardUnusable := false
		localUntil := time.Time{}

		if cand.Model != "" {
			tk := terminalCooldownKey{Provider: cand.Provider, Model: cand.Model}
			if c.terminalCooldown.CoolingDown(tk) {
				localBlocked = true
				if cdErr := c.terminalCooldown.CooldownError(tk); cdErr != nil {
					if te, ok := cdErr.(*terminalCooldownError); ok && te.until.After(localUntil) {
						localUntil = te.until
					}
				}
			}
		}
		if !localBlocked && machine != "" {
			if lh, bad := c.LauncherUnusableFor(ctx, machine, ln, cand.Model); bad {
				blocked, transient, lhUntil := c.launcherHealthBlocksModel(ctx, machine, ln, cand.Model, lh, isProbe, recoveredAt)
				if blocked {
					localBlocked = true
					if !transient {
						hardUnusable = true
					}
					if lhUntil.After(localUntil) {
						localUntil = lhUntil
					}
				}
			}
		}
		if !localBlocked && machine != "" && cand.Model != "" {
			if lh, out := c.modelQuotaUnavailable(ctx, machine, ln, cand.Model, false); out {
				localBlocked = true
				if reset, ok := lh.LimitReset(); ok && reset.After(localUntil) {
					localUntil = reset
				}
			}
		}
		if !localBlocked && !isProbe && machine != "" && cand.Model != "" {
			if capUntil, cooling := c.ModelCapacityCooldown(ctx, machine, ln, "", cand.Model, now); cooling {
				localBlocked = true
				if capUntil.After(localUntil) {
					localUntil = capUntil
				}
			}
		}

		if isProbe {
			if localBlocked {
				if claimProbe {
					c.purposeHealth.deferProbeUntil(key, probeToken, localUntil)
				}
				if localUntil.After(openUntil) {
					openUntil = localUntil
				}
				degraded = append(degraded, degradedCandidate{
					idx:          i,
					binding:      cand,
					hardUnusable: hardUnusable,
					openUntil:    openUntil,
					lastFailedAt: lastFailedAt,
				})
				continue
			}
			fbLabel := ""
			if i > 0 {
				fbLabel = launcherFallbackLabel(cand.Provider, cand.Model)
				if claimProbe {
					c.purposeHealth.NoteFallbackRouted(primaryKey, fbLabel, c.hostLogf())
				}
			}
			return cand, launcherBackupSelection{
				probeKey:      key,
				probeToken:    probeToken,
				probeDue:      true,
				primaryKey:    primaryKey,
				fallbackLabel: fbLabel,
				committed:     claimProbe,
			}
		}

		if decision == purposeRoutePrimary && !localBlocked {
			fbLabel := ""
			if i == 0 {
				if claimProbe {
					c.purposeHealth.clearActiveFallback(primaryKey)
				}
			} else {
				fbLabel = launcherFallbackLabel(cand.Provider, cand.Model)
				if claimProbe {
					c.purposeHealth.NoteFallbackRouted(primaryKey, fbLabel, c.hostLogf())
				}
			}
			return cand, launcherBackupSelection{
				primaryKey:    primaryKey,
				fallbackLabel: fbLabel,
				committed:     claimProbe,
			}
		}

		effectiveUntil := openUntil
		if localUntil.After(effectiveUntil) {
			effectiveUntil = localUntil
		}
		degraded = append(degraded, degradedCandidate{
			idx:          i,
			binding:      cand,
			hardUnusable: hardUnusable,
			openUntil:    effectiveUntil,
			lastFailedAt: lastFailedAt,
		})
	}

	// All-cooldown exhaustion: safely degrade without ever returning an empty binding.
	// Prefer transient-cooling over hard-unusable, then soonest openUntil, then least-recently-failed,
	// then configured order (primary first on tie).
	if len(degraded) == 0 {
		if claimProbe {
			c.purposeHealth.clearActiveFallback(primaryKey)
		}
		return primary, launcherBackupSelection{primaryKey: primaryKey, committed: claimProbe}
	}
	best := degraded[0]
	for _, d := range degraded[1:] {
		if launcherDegradedBetter(d.hardUnusable, d.openUntil, d.lastFailedAt, d.idx, best.hardUnusable, best.openUntil, best.lastFailedAt, best.idx) {
			best = d
		}
	}
	fbLabel := ""
	if best.idx == 0 {
		if claimProbe {
			c.purposeHealth.clearActiveFallback(primaryKey)
		}
	} else {
		fbLabel = launcherFallbackLabel(best.binding.Provider, best.binding.Model)
		if claimProbe {
			c.purposeHealth.NoteFallbackRouted(primaryKey, fbLabel, c.hostLogf())
		}
	}
	return best.binding, launcherBackupSelection{
		primaryKey:    primaryKey,
		fallbackLabel: fbLabel,
		committed:     claimProbe,
	}
}

func launcherDegradedBetter(
	aHard bool, aUntil, aFailed time.Time, aIdx int,
	bHard bool, bUntil, bFailed time.Time, bIdx int,
) bool {
	if aHard != bHard {
		return !aHard
	}
	aHasUntil, bHasUntil := !aUntil.IsZero(), !bUntil.IsZero()
	if aHasUntil != bHasUntil {
		return aHasUntil
	}
	if aHasUntil && !aUntil.Equal(bUntil) {
		return aUntil.Before(bUntil)
	}
	aHasFailed, bHasFailed := !aFailed.IsZero(), !bFailed.IsZero()
	if aHasFailed != bHasFailed {
		return !aHasFailed
	}
	if aHasFailed && !aFailed.Equal(bFailed) {
		return aFailed.Before(bFailed)
	}
	return aIdx < bIdx
}
