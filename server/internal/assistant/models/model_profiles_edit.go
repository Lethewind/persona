package models

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- checking a profile ----

type modelProfileBadInputError struct{ err error }

func (e modelProfileBadInputError) Error() string { return e.err.Error() }
func (e modelProfileBadInputError) Unwrap() error { return e.err }

func validProfileValue(v string) bool {
	return v == strings.TrimSpace(v) && !strings.ContainsAny(v, "\r\n\t\x00") && len(v) <= modelProfileValue
}

// CheckModelProfile is what saving p needs: its id, name and the form of what it sets. Whether the providers and
// models can run is checked when it is switched to (applyModelProfile), against the configuration of that moment.
func CheckModelProfile(p *ModelProfile, stored []StoredLauncher) error {
	return checkModelProfile(p, len(p.Tiers), stored, nil, nil)
}

func checkModelProfile(p *ModelProfile, tierCount int, stored []StoredLauncher, agentFor func(string, string) string, purposeProvider func(string, string) (string, string)) error {
	p.Name, p.Description = strings.TrimSpace(p.Name), strings.TrimSpace(p.Description)
	if !modelProfileID.MatchString(p.ID) || p.ID == modelProfileRolling {
		return i18n.Err("assistant-model_profiles.err_id")
	}
	if p.Name == "" || utf8.RuneCountInString(p.Name) > modelProfileName || strings.ContainsAny(p.Name, "\r\n\x00") {
		return i18n.Err("assistant-model_profiles.err_name", i18n.Args{"max": modelProfileName})
	}
	if utf8.RuneCountInString(p.Description) > modelProfileAbout || strings.ContainsRune(p.Description, 0) {
		return i18n.Err("assistant-model_profiles.err_description", i18n.Args{"max": modelProfileAbout})
	}
	for id, b := range p.Purposes {
		if err := checkExternalPurpose(b); err != nil {
			return err
		}
		if !slices.Contains(ModelCategoryIDs, id) {
			return i18n.Err("assistant-model_profiles.err_purpose", i18n.Args{"purpose": strconv.Quote(id), "purposes": strings.Join(ModelCategoryIDs, ", ")})
		}
		if b.ConfigDir != "" {
			return i18n.Err("assistant-model_profiles.err_config_dir")
		}
		for field, v := range map[string]string{"provider": b.Provider, "model": b.Model} {
			if !validProfileValue(v) {
				return i18n.Err("assistant-model_profiles.err_value", i18n.Args{"where": id, "field": field})
			}
		}
		kind := ""
		for _, purpose := range ModelPurposes {
			if purpose.ID == id {
				kind = purpose.Kind
				break
			}
		}
		if b.Effort != "" {
			levels := effortLevelsForKind(kind)
			if !slices.Contains(levels, b.Effort) && slices.Contains(proto.CodexEffortLevels, b.Effort) {
				provider, machine := b.Provider, ""
				if purposeProvider != nil {
					provider, machine = purposeProvider(id, provider)
				}
				levels = profilePurposeEffortLevels(kind, provider, machine, stored, agentFor)
			}
			if proto.IsOrchestratorModelID(b.Model) || !slices.Contains(levels, b.Effort) {
				return profileEffortErr(id, b.Effort, levels)
			}
		}
		if err := b.Orchestrator.Validate(); err != nil {
			return modelProfileBadInputError{err}
		}
		b.Orchestrator = b.Orchestrator.Value()
		if !(&b.Orchestrator).Empty() {
			if b.Model != "" && !proto.IsOrchestratorModelID(b.Model) {
				return modelProfileBadInputError{errors.New("orchestrator planner and executor settings require an Orchestrator model")}
			}
			name, ok := strings.CutPrefix(b.Provider, "launcher.")
			if !ok || name == "" {
				return modelProfileBadInputError{errors.New("orchestrator planner and executor settings require an Antigravity launcher")}
			}
			agent := ""
			for _, l := range stored {
				if l.Name == name {
					if l.Kind != "" && l.Kind != "launcher" {
						return modelProfileBadInputError{errors.New("orchestrator planner and executor settings require an Antigravity launcher")}
					}
					agent = l.AgentType()
					break
				}
			}
			if agent == "" && slices.Contains([]string{"claude", "codex", "traex", "agy", "omp", "pi", "cursor"}, name) {
				agent = name
			}
			if agent != "" && agent != "agy" {
				return modelProfileBadInputError{errors.New("orchestrator planner and executor settings require an Antigravity launcher")}
			}
		}
		p.Purposes[id] = b
		if b.PermissionMode != "" {
			if kind != "launcher" {
				return i18n.Err("assistant-models.err_permission_mode_launcher_only")
			}
			if !slices.Contains(proto.PermissionModes, b.PermissionMode) {
				return profilePermissionModeErr(id, b.PermissionMode)
			}
			if name, ok := strings.CutPrefix(b.Provider, "launcher."); ok {
				agent := ""
				for _, l := range stored {
					if l.Name == name {
						agent = l.AgentType()
						break
					}
				}
				if agent == "" && slices.Contains([]string{"codex", "traex", "agy", "omp", "pi", "cursor"}, name) {
					agent = name
				}
				if !PermissionModeSupportedForPurpose(id, agent, 0, b.PermissionMode) {
					return i18n.Err("assistant-models.err_permission_mode_unsupported")
				}
			}
		}
	}
	for name, m := range p.Launchers {
		if proto.IsExternalLauncher(name) {
			return i18n.Err("external-adapter.purpose_unsupported")
		}
		i := slices.IndexFunc(stored, func(l StoredLauncher) bool { return l.Name == name })
		if i < 0 {
			return i18n.Err("assistant-model_profiles.err_launcher_missing", i18n.Args{"launcher": name})
		}
		empty := true
		for _, f := range LauncherModelFields(&m, nil) {
			v := *f.Set
			if v == nil {
				continue
			}
			empty = false
			if !validProfileValue(*v) {
				return i18n.Err("assistant-model_profiles.err_value", i18n.Args{"where": name, "field": f.Name})
			}
			if f.Name == "model" && *v == "" {
				return i18n.Err("assistant-model_profiles.err_launcher_model", i18n.Args{"launcher": name})
			}
			if f.Name == "effort" && *v != "" {
				levels := proto.EffortLevels
				if stored[i].Kind != "api" {
					levels = ProviderEffortVocab("launcher", stored[i].AgentType())
				}
				if !slices.Contains(levels, *v) {
					return profileEffortErr(name, *v, levels)
				}
			}
			if stored[i].Kind == "api" && f.Name != "model" && *v != "" {
				return i18n.Err("assistant-model_profiles.err_launcher_api", i18n.Args{"launcher": name, "field": f.Name})
			}
		}
		if empty {
			delete(p.Launchers, name)
		}
	}
	if err := checkModelTiers(p.Tiers, tierCount, stored, agentFor); err != nil {
		return err
	}
	if len(p.Purposes) == 0 {
		p.Purposes = nil
	}
	if len(p.Launchers) == 0 {
		p.Launchers = nil
	}
	if len(p.Tiers) == 0 {
		p.Tiers = nil
	}
	return nil
}

// CheckStartHostName refuses a host no start can name: agy, the Antigravity companion, or an engine host. "" is the
// computer's default host.
func CheckStartHostName(host string) error {
	if host == "" || host == proto.HostAgy || proto.IsEngineHost(host) {
		return nil
	}
	return fmt.Errorf("host %q is not where an Agent can start: name agy (the Antigravity companion) or an engine host (%s), "+
		"or leave it out", host, strings.Join(proto.EngineHostIDs, ", "))
}

// CheckModelTiers is what saving tiers needs (normalized in place): names, at most maxTierCandidates candidates each,
// a launcher per candidate, model ids, effort levels, speeds, permission modes, one-line descriptions, and aliases
// that are tier names no other tier has or answers to. Whether a launcher exists is the editor's to check
// (settings_tiers.go): a ~/.zshrc one is known only to its computers.
func CheckModelTiers(tiers map[string]ModelTier, stored ...[]StoredLauncher) error {
	var list []StoredLauncher
	if len(stored) > 0 {
		list = stored[0]
	}
	return checkModelTiers(tiers, len(tiers), list, nil)
}

// CheckModelProfileTiers validates the collaboration catalog, including the reserved role's alias ownership.
func (c *Component) CheckModelProfileTiers(ctx context.Context, tiers map[string]ModelTier) error {
	stored, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return err
	}
	return checkModelTiers(tiers, customTierCount(tiers), stored, func(machine, name string) string { return c.profileShellAgent(ctx, machine, name) })
}

func checkModelTiers(tiers map[string]ModelTier, tierCount int, stored []StoredLauncher, agentFor func(string, string) string) error {
	if tierCount > MaxModelTiers {
		return i18n.Err("assistant-model_profiles.err_tiers", i18n.Args{"max": MaxModelTiers})
	}
	for name, t := range tiers {
		if !settings.ValidTierName(name) {
			return i18n.Err("assistant-model_profiles.err_tier_name", i18n.Args{"tier": name})
		}
		if len(t.Candidates) > MaxTierCandidates {
			return i18n.Err("assistant-model_profiles.err_tier_candidates", i18n.Args{"tier": name, "max": MaxTierCandidates})
		}
		t.Normalize()
		if _, ok := assistantwire.CanonicalCandidatePolicy(t.CandidatePolicy); !ok {
			return i18n.Err("assistant-model_profiles.err_tier_candidate_policy", i18n.Args{"tier": name, "policy": t.CandidatePolicy})
		}
		if _, ok := assistantwire.CanonicalQuotaClass(t.QuotaClass); !ok {
			return i18n.Err("assistant-model_profiles.err_tier_quota_class", i18n.Args{"tier": name, "class": t.QuotaClass})
		}
		if _, ok := assistantwire.CanonicalDelegationMode(t.DelegationMode); !ok {
			return i18n.Err("assistant-model_profiles.err_role_delegation_mode", i18n.Args{"tier": name, "mode": t.DelegationMode})
		}
		if t.PipelineKind != "" && !t.PipelineKind.Valid() {
			return i18n.Err("assistant-model_profiles.err_role_pipeline_kind", i18n.Args{"tier": name, "kind": string(t.PipelineKind)})
		}
		if name == assistantwire.SuperviseRole && (t.Readonly || t.Delegation() == assistantwire.DelegationModeAlways) {
			return i18n.Err("assistant-model_profiles.err_role_system_constraint", i18n.Args{"tier": name})
		}
		if t.Readonly {
			for i, c := range t.List() {
				if c.PermissionMode != "" && !readonlyPermissionMode(c.PermissionMode) {
					return i18n.Err("assistant-model_profiles.err_role_readonly_permission", i18n.Args{
						"tier": candidateWhere(name, i), "mode": c.PermissionMode,
					})
				}
			}
		}
		if t.Balanced && !workingBalancedPool(t) {
			return i18n.Err("assistant-model_profiles.err_tier_balanced", i18n.Args{"tier": name})
		}
		if CheckStartHostName(t.StartHost()) != nil {
			return i18n.Err("assistant-model_profiles.err_value", i18n.Args{"where": name, "field": "host"})
		}
		for i, c := range t.List() {
			if err := checkTierCandidate(candidateWhere(name, i), c, stored, agentFor); err != nil {
				return err
			}
		}
		if err := checkTierText(name, &t); err != nil {
			return err
		}
		tiers[name] = t
	}
	// Aliases resolve a name to one tier only: none is a tier's name, and none is two tiers' alias.
	owner := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(tiers)) {
		t := tiers[name]
		if len(t.Aliases) > MaxTierAliases {
			return i18n.Err("assistant-model_profiles.err_tier_alias", i18n.Args{"tier": name, "alias": t.Aliases[MaxTierAliases]})
		}
		for _, a := range t.Aliases {
			_, isTier := tiers[a]
			if _, taken := owner[a]; taken || isTier || !settings.ValidTierName(a) {
				return i18n.Err("assistant-model_profiles.err_tier_alias", i18n.Args{"tier": name, "alias": a})
			}
			owner[a] = name
		}
	}
	return nil
}

// candidateWhere names candidate i of tier name in a message: the tier itself for candidate 0 (as before candidates),
// "name #2" for the second.
func candidateWhere(name string, i int) string {
	if i == 0 {
		return name
	}
	return name + " #" + strconv.Itoa(i+1)
}

// readonlyPermissionMode reports whether a permission mode confines an Agent to reading and planning. A read-only
// role may carry only these (or no mode, letting the resolver's read-only intent settle it).
func readonlyPermissionMode(mode string) bool {
	switch strings.TrimSpace(mode) {
	case "", "plan", "readonly":
		return true
	default:
		return false
	}
}

// checkTierCandidate is what one candidate of a tier needs: a launcher Persona can start an Agent on, and the form of
// its model, effort, speed and permission mode.
func checkTierText(name string, t *ModelTier) error {
	if t.Description = strings.TrimSpace(t.Description); utf8.RuneCountInString(t.Description) > ModelTierAbout ||
		strings.ContainsAny(t.Description, "\r\n\x00") {
		return i18n.Err("assistant-model_profiles.err_tier_description", i18n.Args{"tier": name, "max": ModelTierAbout})
	}
	if t.DisplayName = strings.TrimSpace(t.DisplayName); utf8.RuneCountInString(t.DisplayName) > modelTierNameLimit ||
		strings.ContainsAny(t.DisplayName, "\r\n\t\x00") {
		return i18n.Err("assistant-model_profiles.err_role_display_name", i18n.Args{"tier": name, "max": modelTierNameLimit})
	}
	if t.Prompt = strings.TrimSpace(t.Prompt); utf8.RuneCountInString(t.Prompt) > modelTierPromptLimit || strings.ContainsRune(t.Prompt, 0) {
		return i18n.Err("assistant-model_profiles.err_role_prompt", i18n.Args{"tier": name, "max": modelTierPromptLimit})
	}
	return nil
}

func checkTierCandidate(where string, c TierCandidate, stored []StoredLauncher, agentFor func(string, string) string) error {
	if proto.IsExternalLauncher(c.Launcher) {
		return i18n.Err("external-adapter.purpose_unsupported")
	}
	if c.Launcher == "" {
		return i18n.Err("assistant-model_profiles.err_tier_launcher", i18n.Args{"tier": where})
	}
	for field, v := range map[string]string{"launcher": c.Launcher, "model": c.Model} {
		if !validProfileValue(v) || strings.Contains(v, " ") {
			return i18n.Err("assistant-model_profiles.err_value", i18n.Args{"where": where, "field": field})
		}
	}
	if c.Effort != "" {
		levels := append([]string{"none"}, proto.EffortLevels...)
		if !slices.Contains(levels, c.Effort) && slices.Contains(proto.CodexEffortLevels, c.Effort) {
			launcher := profileEffortProvider(c.Launcher, "", stored, agentFor)
			if launcher.Kind == "launcher" {
				levels = append([]string{"none"}, ProviderEffortVocab("launcher", launcher.Agent)...)
			}
		}
		if proto.IsOrchestratorModelID(c.Model) || !slices.Contains(levels, c.Effort) {
			return profileEffortErr(where, c.Effort, levels)
		}
	}
	if err := c.Orchestrator.Validate(); err != nil {
		return modelProfileBadInputError{err}
	}
	if !(&c.Orchestrator).Empty() {
		if c.Model != "" && !proto.IsOrchestratorModelID(c.Model) {
			return modelProfileBadInputError{errors.New("orchestrator planner and executor settings require an Orchestrator model")}
		}
		agent := ""
		for _, l := range stored {
			if l.Name == c.Launcher {
				if l.Kind != "" && l.Kind != "launcher" {
					return modelProfileBadInputError{errors.New("orchestrator planner and executor settings require an Antigravity launcher")}
				}
				agent = l.AgentType()
				break
			}
		}
		if agent == "" && slices.Contains([]string{"claude", "codex", "traex", "agy", "omp", "pi", "cursor"}, c.Launcher) {
			agent = c.Launcher
		}
		if agent != "" && agent != "agy" {
			return modelProfileBadInputError{errors.New("orchestrator planner and executor settings require an Antigravity launcher")}
		}
	}
	if !proto.ValidSpeed(c.Speed) {
		return i18n.Err("assistant-model_profiles.err_tier_speed", i18n.Args{"tier": where, "speed": c.Speed})
	}
	if c.PermissionMode != "" {
		if !slices.Contains(proto.PermissionModes, c.PermissionMode) {
			return profilePermissionModeErr(where, c.PermissionMode)
		}
		if slices.Contains([]string{"omp", "traex", "pi"}, c.Launcher) {
			return i18n.Err("assistant-models.err_permission_mode_unsupported")
		}
	}
	return nil
}

// CheckTierModel is what a tier added or changed needs of its models: each goes to the agent as --model, so one that
// is no model id would fail every start on it (#1644). Only the candidates added or changed since was (nil: a new
// tier) are held to it: a tier saved before this was checked is left as it is, so a switch or an edit of something
// else never stops on it (a start on one says why).
func CheckTierModel(name string, t ModelTier, was *ModelTier) error {
	var before []TierCandidate
	if was != nil {
		before = was.List()
	}
	for i, c := range t.List() {
		if i < len(before) && before[i].Model == c.Model {
			continue
		}
		if c.Model != "" && !proto.ValidModelID(c.Model) {
			return i18n.Err("assistant-model_profiles.err_tier_model", i18n.Args{"tier": candidateWhere(name, i), "model": c.Model})
		}
	}
	return nil
}

func profileEffortErr(where, effort string, levels []string) error {
	return i18n.Err("assistant-model_profiles.err_effort", i18n.Args{"where": where, "effort": effort, "levels": strings.Join(levels, " / ")})
}

func profilePermissionModeErr(where, mode string) error {
	return i18n.Err("assistant-model_profiles.err_permission_mode", i18n.Args{"where": where, "mode": mode, "modes": strings.Join(proto.PermissionModes, " / ")})
}

func profileEffortProvider(name, machine string, stored []StoredLauncher, agentFor func(string, string) string) ModelProvider {
	for _, l := range stored {
		if l.Name == name {
			return ModelProvider{Kind: cmp.Or(l.Kind, "launcher"), Source: "persona", API: l.API, Agent: l.AgentType()}
		}
	}
	agent := AssistantKind(name)
	if agentFor != nil {
		agent = agentFor(machine, name)
	}
	return ModelProvider{Kind: "launcher", Agent: agent}
}

func profilePurposeEffortLevels(kind, provider, machine string, stored []StoredLauncher, agentFor func(string, string) string) []string {
	name, ok := strings.CutPrefix(provider, "launcher.")
	if !ok || name == "" {
		return effortLevelsForKind(kind)
	}
	l := profileEffortProvider(name, machine, stored, agentFor)
	return effortLevelsForPurpose(kind, &l, l.Agent)
}

// A portable profile has no target computer for a tier. Use a shell alias's reported type only when the
// computers that report it agree. A model name or an alias that happens to start with "codex" is not evidence.
func (c *Component) profileShellAgent(ctx context.Context, machine, name string) string {
	agents := map[string]string{}
	for _, m := range c.ZshrcLaunchers(ctx, false, machine) {
		for _, l := range m.Launchers {
			if l.Name == name {
				agents[m.MachineID] = viewAgent(LauncherView{Name: name, Agent: l.Agent})
				break
			}
		}
	}
	for id := range c.host.Hello(ctx).Models.Launchers {
		if l, ok := c.ConfiguredLauncher(ctx, id, name); ok {
			if l.AgentType != "" {
				agents[id] = l.AgentType
			} else if _, known := agents[id]; !known {
				agents[id] = viewAgent(LauncherView{Name: name, Agent: l.Agent})
			}
		}
	}
	if machine != "" {
		if agent, ok := agents[machine]; ok {
			return agent
		}
	} else {
		var agent string
		for _, other := range agents {
			if other == "" || (agent != "" && other != agent) {
				return ""
			}
			agent = other
		}
		if agent != "" {
			return agent
		}
	}
	return AssistantKind(name)
}

func (e modelEvaluator) checkModelProfile(p *ModelProfile, tierCount int, stored []StoredLauncher) error {
	agentFor := func(machine, name string) string { return e.c.profileShellAgent(e.ctx, machine, name) }
	return checkModelProfile(p, tierCount, stored, agentFor, func(id, provider string) (string, string) {
		purpose, err := e.definition(id)
		if err != nil {
			return provider, ""
		}
		if provider == "" {
			if effective, err := e.resolve(id, nil); err == nil {
				provider = effective.Provider
			}
		}
		if purpose.Kind == "api" {
			return provider, cmp.Or(purpose.MachineID, e.c.host.Settings(e.ctx).machineID)
		}
		return provider, purpose.MachineID
	})
}

func (e modelEvaluator) checkProfilePermissionModes(p ModelProfile) error {
	for id, b := range p.Purposes {
		if b.PermissionMode == "" {
			continue
		}
		provider := b.Provider
		if provider == "" {
			if eff, err := e.resolve(id, nil); err == nil {
				provider = eff.Provider
			}
		}
		name, ok := strings.CutPrefix(provider, "launcher.")
		if !ok || name == "" {
			continue
		}
		machine := ""
		if id == "assistant" {
			machine = e.c.host.Settings(e.ctx).machineID
		}
		agent, listed := e.c.launcherPermissionModeDetails(e.ctx, machine, name, nil)
		if !PermissionModeSupportedForPurpose(id, agent, listed, b.PermissionMode) {
			return i18n.Err("assistant-models.err_permission_mode_unsupported")
		}
	}
	for _, t := range p.Tiers {
		for _, c := range t.List() {
			if c.PermissionMode == "" {
				continue
			}
			if !slices.Contains(e.c.PermissionModesForLauncher(e.ctx, "", c.Launcher, nil), c.PermissionMode) {
				return i18n.Err("assistant-models.err_permission_mode_unsupported")
			}
		}
	}
	return nil
}

// CheckModelProfileForSave normalizes and validates the exact profile a save or approval card will store. saved tiers
// are the pre-edit tiers: only added or changed tier models are held to the newer model-ID check.
func (c *Component) CheckModelProfileForSave(ctx context.Context, p *ModelProfile, saved map[string]ModelTier) error {
	stored, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return err
	}
	ctx = WithManagedSnapshot(ctx, stored)
	if err := c.ProjectTiers(ctx, p.Tiers); err != nil {
		return err
	}
	snapshot := profileLauncherSnapshot(stored, p.Launchers)
	next := c.modelEvaluator(WithSettingsMemo(ctx)).prospective(p.Purposes, snapshot)
	if p.Purposes, err = next.normalizeProfilePurposes(); err != nil {
		return err
	}
	next.overlay = p.Purposes
	tierCount := len(p.Tiers)
	if _, legacy := saved[SuperviseRole]; legacy {
		tierCount = customTierCount(p.Tiers)
	}
	if err := next.checkModelProfile(p, tierCount, snapshot); err != nil {
		return err
	}
	if err := next.checkProfilePermissionModes(*p); err != nil {
		return err
	}
	for name, tier := range p.Tiers {
		var before *ModelTier
		if was, ok := saved[name]; ok {
			before = &was
		}
		if err := CheckTierModel(name, tier, before); err != nil {
			return err
		}
	}
	p.DefaultRole = configuredRole(p.Tiers, p.DefaultRole)
	return nil
}

// ---- editing ----

// SaveModelProfile changes (or makes) profile id with edit, at the profiles' revision when one is given; the history
// says who. Saving the profile in use does not switch to it again: its changes run after the next switch (its tiers
// at the next start on one, as they are read then).
func (c *Component) SaveModelProfile(ctx context.Context, revision *int64, id string, by ProfileActor, edit func(p *ModelProfile, exists bool) error) (ModelProfile, error) {
	c.models.Mu.Lock()
	p, active, err := c.saveModelProfileLocked(ctx, revision, id, by, edit)
	c.models.Mu.Unlock()
	if err == nil {
		c.ProfileEvent(ctx, active)
	}
	return p, err
}

func (c *Component) saveModelProfileLocked(ctx context.Context, revision *int64, id string, by ProfileActor, edit func(p *ModelProfile, exists bool) error) (ModelProfile, string, error) {
	ps, err := c.ModelProfilesLocked(ctx)
	if err != nil {
		return ModelProfile{}, "", err
	}
	if revision != nil && *revision != ps.Revision {
		return ModelProfile{}, "", ErrModelProfileConflict
	}
	i := slices.IndexFunc(ps.Profiles, func(p ModelProfile) bool { return p.ID == id })
	p := ModelProfile{ID: id}
	before := ModelProfile{}
	if i >= 0 {
		before = CloneModelProfile(ps.Profiles[i])
		p = CloneModelProfile(before)
	} else if len(ps.Profiles) >= maxModelProfiles {
		return p, "", i18n.Err("assistant-model_profiles.err_profiles", i18n.Args{"max": maxModelProfiles})
	}
	if err := edit(&p, i >= 0); err != nil {
		return p, "", err
	}
	p.ID = id
	if err := c.CheckModelProfileForSave(ctx, &p, before.Tiers); err != nil {
		return p, "", err
	}
	changed := ModelProfileChangedFields(before, p)
	now := time.Now().UTC()
	p.UpdatedAt = now
	if i >= 0 {
		ps.Profiles[i] = p
	} else {
		ps.Profiles = append(ps.Profiles, p)
	}
	ps.Revision++
	state, err := c.ReadModelProfileState(ctx)
	if err != nil {
		return p, "", err
	}
	state.record(ModelProfileEvent{At: now, Action: "save", To: id, By: by, Changed: changed})
	if err := c.putModelProfileSettings(ctx, map[string]any{ModelProfilesKey: ps, ModelProfileStateKey: state}); err != nil {
		return p, "", err
	}
	c.host.ProfileChanged(ctx)
	return p, state.Active, nil
}

// DeleteModelProfile removes a saved profile and clears its active designation if in use.
func (c *Component) DeleteModelProfile(ctx context.Context, revision *int64, id string, by ProfileActor) error {
	c.models.Mu.Lock()
	active, err := c.deleteModelProfileLocked(ctx, revision, id, by)
	c.models.Mu.Unlock()
	if err == nil {
		c.ProfileEvent(ctx, active)
	}
	return err
}

func (c *Component) deleteModelProfileLocked(ctx context.Context, revision *int64, id string, by ProfileActor) (string, error) {
	ps, err := c.ModelProfilesLocked(ctx)
	if err != nil {
		return "", err
	}
	if revision != nil && *revision != ps.Revision {
		return "", ErrModelProfileConflict
	}
	i := slices.IndexFunc(ps.Profiles, func(p ModelProfile) bool { return p.ID == id })
	if i < 0 {
		return "", ErrModelProfileNotFound
	}
	state, err := c.ReadModelProfileState(ctx)
	if err != nil {
		return "", err
	}
	if state.Active == id {
		state.clearActive()
	}
	ps.Profiles = slices.Delete(ps.Profiles, i, i+1)
	ps.Revision++
	state.record(ModelProfileEvent{At: time.Now().UTC(), Action: "delete", To: id, By: by})
	if err := c.putModelProfileSettings(ctx, map[string]any{ModelProfilesKey: ps, ModelProfileStateKey: state}); err != nil {
		return "", err
	}
	c.host.ProfileChanged(ctx)
	return state.Active, nil
}

func (c *Component) DeactivateModelProfile(ctx context.Context, by ProfileActor) error {
	c.models.Mu.Lock()
	changed, err := c.DeactivateModelProfileLocked(ctx, by)
	c.models.Mu.Unlock()
	if err == nil && changed {
		c.host.ProfileChanged(ctx)
		c.ProfileEvent(ctx, "")
	}
	return err
}

func (c *Component) DeactivateModelProfileLocked(ctx context.Context, by ProfileActor) (bool, error) {
	state, err := c.ReadModelProfileState(ctx)
	if err != nil || state.Active == "" {
		return false, err
	}
	state.record(ModelProfileEvent{At: time.Now().UTC(), Action: "deactivate", From: state.Active, By: by})
	state.clearActive()
	if err := c.putModelProfileSettings(ctx, map[string]any{ModelProfileStateKey: state}); err != nil {
		return false, err
	}
	return true, nil
}

func (c *Component) ClearModelProfiles(ctx context.Context, revision *int64, by ProfileActor) error {
	c.models.Mu.Lock()
	err := c.ClearModelProfilesLocked(ctx, revision, by)
	c.models.Mu.Unlock()
	if err == nil {
		c.host.ProfileChanged(ctx)
		c.ProfileEvent(ctx, "")
	}
	return err
}

func (c *Component) ClearModelProfilesLocked(ctx context.Context, revision *int64, by ProfileActor) error {
	ps, err := c.ModelProfilesLocked(ctx)
	if err != nil {
		return err
	}
	if revision != nil && *revision != ps.Revision {
		return ErrModelProfileConflict
	}
	state, err := c.ReadModelProfileState(ctx)
	if err != nil {
		return err
	}
	state.record(ModelProfileEvent{At: time.Now().UTC(), Action: "clear", From: state.Active, By: by})
	state.clearActive()
	state.SetRollbacks(nil)
	catalog := ModelProfiles{Revision: ps.Revision + 1, Profiles: []ModelProfile{}}
	return c.putModelProfileSettings(ctx, map[string]any{ModelProfilesKey: catalog, ModelProfileStateKey: state})
}

// SaveTierProfiles saves the catalog and its history together, then tells the apps.
func (c *Component) SaveTierProfiles(ctx context.Context, edit func(int64, []ModelProfile, time.Time) ([]string, error)) (string, error) {
	c.models.Mu.Lock()
	active, err := c.saveTierProfilesLocked(ctx, edit)
	c.models.Mu.Unlock()
	if err == nil {
		c.ProfileEvent(ctx, active)
	}
	return active, err
}

func (c *Component) saveTierProfilesLocked(ctx context.Context, edit func(int64, []ModelProfile, time.Time) ([]string, error)) (string, error) {
	ps, err := c.ModelProfilesLocked(ctx)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	paths, err := edit(ps.Revision, ps.Profiles, now)
	if err != nil {
		return "", err
	}
	state, err := c.ReadModelProfileState(ctx)
	if err != nil {
		return "", err
	}
	state.record(ModelProfileEvent{At: now, Action: "save", By: ProfileActor{Kind: "assistant"}, Changed: paths})
	ps.Revision++
	if err := c.putModelProfileSettings(ctx, map[string]any{ModelProfilesKey: ps, ModelProfileStateKey: state}); err != nil {
		return "", err
	}
	c.host.ProfileChanged(ctx)
	return state.Active, nil
}

// ModelProfileChangedFields is the save audit's ground truth. It deliberately excludes UpdatedAt and describes the
// stored value, not ModelProfileView.Changes (which is drift from the current configuration).
func ModelProfileChangedFields(before, after ModelProfile) []string {
	var changed []string
	if before.Name != after.Name {
		changed = append(changed, "name")
	}
	if before.Description != after.Description {
		changed = append(changed, "description")
	}
	if before.DefaultRole != after.DefaultRole {
		changed = append(changed, "default_role")
	}
	purposeIDs := map[string]bool{}
	for id := range before.Purposes {
		purposeIDs[id] = true
	}
	for id := range after.Purposes {
		purposeIDs[id] = true
	}
	for _, id := range slices.Sorted(maps.Keys(purposeIDs)) {
		a, aok := before.Purposes[id]
		b, bok := after.Purposes[id]
		if aok != bok || a != b {
			changed = append(changed, "purposes."+id)
		}
	}
	launcherNames := map[string]bool{}
	for name := range before.Launchers {
		launcherNames[name] = true
	}
	for name := range after.Launchers {
		launcherNames[name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(launcherNames)) {
		a, aok := before.Launchers[name]
		b, bok := after.Launchers[name]
		fieldChanged := false
		af, bf := LauncherModelFields(&a, nil), LauncherModelFields(&b, nil)
		for i := range af {
			av, bv := *af[i].Set, *bf[i].Set
			if (av == nil) != (bv == nil) || av != nil && *av != *bv {
				changed = append(changed, "launchers."+name+"."+af[i].Name)
				fieldChanged = true
			}
		}
		if aok != bok && !fieldChanged {
			changed = append(changed, "launchers."+name)
		}
	}
	tierNames := map[string]bool{}
	for name := range before.Tiers {
		tierNames[name] = true
	}
	for name := range after.Tiers {
		tierNames[name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(tierNames)) {
		a, aok := before.Tiers[name]
		b, bok := after.Tiers[name]
		if aok != bok || !a.Equal(b) {
			changed = append(changed, "tiers."+name)
		}
	}
	return changed
}
