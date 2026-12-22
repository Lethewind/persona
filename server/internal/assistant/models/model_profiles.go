package models

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// Model profiles (docs/assistant/model-profiles.md): a named set of model choices the user switches between in one
// step — "performance" while the strong models' quota lasts, "economy" when it runs short. A profile holds each
// category's choice (the model configuration's records, models.go), the model fields of providers added in Persona
// (launchers.managed, models_launchers.go) and named tiers an Agent can be started on (agent_start, task_plan). A
// switch writes all of it in one transaction and keeps what it replaced, so one rollback undoes it; every switch,
// rollback and edit is in the history. Users can create profiles or use their model settings directly.

const (
	ModelProfilesKey     = "model_profiles"       // modelProfiles: the profiles
	ModelProfileStateKey = "model_profiles.state" // modelProfileState: which one is in use, the rollback, the history

	maxModelProfiles     = 20
	MaxModelTiers        = 12
	MaxTierCandidates    = 6 // the ordered candidates one tier lists (#14700)
	MaxTierAliases       = 8 // older names one tier answers to
	maxProfileEvents     = 50
	MaxProfileRollbacks  = 10
	modelProfileName     = 40  // runes
	modelProfileAbout    = 300 // runes
	ModelTierAbout       = 500 // runes
	modelTierNameLimit   = 80
	modelTierPromptLimit = 2000
	modelProfileValue    = 200 // bytes of a provider, model or launcher name
	shownProfileEvents   = 20
	modelProfileRolling  = "rollback" // not an id: POST /api/v1/model-profiles/rollback
	LegacyRollbackID     = "previous" // fallback rollback id for legacy single-slot Previous images

	CandidatePolicyPace    = assistantwire.CandidatePolicyPace
	CandidatePolicyOrdered = assistantwire.CandidatePolicyOrdered
)

var (
	modelProfileID = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)
)

// Model profiles share these REST records with the Settings component.
type ModelProfile = assistantwire.ModelProfile
type LauncherModels = assistantwire.LauncherModels
type ModelTier = assistantwire.ModelTier
type TierCandidate = assistantwire.TierCandidate

// LauncherModelFields pairs each model field of a managed launcher a profile can set (by its JSON name) with its value in m and
// the field of l it sets (nil: only m's).
func LauncherModelFields(m *LauncherModels, l *proto.ManagedLauncher) []LauncherField {
	if l == nil {
		l = &proto.ManagedLauncher{}
	}
	return []LauncherField{{"model", &m.Model, &l.Model}, {"small_model", &m.SmallModel, &l.SmallModel},
		{"subagent_model", &m.SubagentModel, &l.SubagentModel}, {"opus_model", &m.OpusModel, &l.OpusModel},
		{"sonnet_model", &m.SonnetModel, &l.SonnetModel}, {"haiku_model", &m.HaikuModel, &l.HaikuModel},
		{"fable_model", &m.FableModel, &l.FableModel}, {"effort", &m.Effort, &l.Effort}}
}

type LauncherField struct {
	Name     string   `json:"-"`
	Set      **string `json:"-"` // the profile's value
	Launcher *string  `json:"-"` // the launcher's
}

func ProfileValue(v string) *string { return &v }

func launcherWithModels(l StoredLauncher, models LauncherModels) StoredLauncher {
	for _, field := range LauncherModelFields(&models, &l.ManagedLauncher) {
		if *field.Set != nil {
			*field.Launcher = **field.Set
		}
	}
	return l
}

// profileLauncherSnapshot overlays a profile's model fields on the managed providers that it can edit.
func profileLauncherSnapshot(stored []StoredLauncher, fields map[string]LauncherModels) []StoredLauncher {
	if len(fields) == 0 {
		return stored
	}
	next := slices.Clone(stored)
	for i, l := range stored {
		if models, ok := fields[l.Name]; ok && l.ChannelAlias == "" {
			next[i] = launcherWithModels(l, models)
		}
	}
	return next
}

// ProfileActor is who switched or edited a profile: a device (its name, from the hub), the hub's own token, the
// assistant (a conversation's tool call), or the manager itself (system: the templates' first use).
type ProfileActor struct {
	Kind string `json:"kind"` // device, hub, assistant, system
	Name string `json:"name,omitempty"`
}

// ModelProfileEvent is one entry of the history.
type ModelProfileEvent struct {
	At      time.Time    `json:"at"`
	Action  string       `json:"action"` // switch, rollback, save, delete, seed
	From    string       `json:"from,omitempty"`
	To      string       `json:"to,omitempty"` // switch, rollback: the profile now in use; save, delete: the profile
	By      ProfileActor `json:"by"`
	Changed []string     `json:"changed,omitempty"` // what a switch or rollback changed: categories, <launcher>.<field>; a tier edit: tiers.<name>
}

type ModelProfiles struct {
	Revision int64          `json:"revision"`
	Profiles []ModelProfile `json:"profiles"`
}

type ModelProfileState struct {
	Active         string              `json:"active,omitempty"` // the profile in use ("" none)
	At             time.Time           `json:"at,omitzero"`
	By             ProfileActor        `json:"by,omitzero"`
	Previous       *ModelProfileImage  `json:"previous,omitempty"`         // latest rollback point (synced with Rollbacks for backward compatibility)
	Rollbacks      []ModelProfileImage `json:"rollbacks,omitempty"`        // oldest first, up to maxProfileRollbacks
	NextRollbackID int64               `json:"next_rollback_id,omitempty"` // monotonic id sequence for rollback points
	RoleRevision   int64               `json:"role_revision,omitempty"`    // advances when a different role catalog becomes live
	Events         []ModelProfileEvent `json:"events,omitempty"`           // oldest first, the last maxProfileEvents
}

// ModelProfileImage is what a switch replaced: the categories' and launcher fields' values before it, and the profile
// that was in use.
type ModelProfileImage struct {
	ID        string                                `json:"id,omitempty"`
	Profile   string                                `json:"profile,omitempty"`
	At        time.Time                             `json:"at"`
	Purposes  map[string]assistantwire.ModelBinding `json:"purposes,omitempty"`
	Launchers map[string]LauncherModels             `json:"launchers,omitempty"`
	Redo      bool                                  `json:"redo,omitempty"` // true when this single entry redoes a rollback
}

func CloneLauncherModels(m LauncherModels) LauncherModels {
	var out LauncherModels
	dst := LauncherModelFields(&out, nil)
	for i, f := range LauncherModelFields(&m, nil) {
		if *f.Set != nil {
			*dst[i].Set = ProfileValue(**f.Set)
		}
	}
	return out
}

func cloneModelProfiles(ps ModelProfiles) ModelProfiles {
	out := ModelProfiles{Revision: ps.Revision, Profiles: make([]ModelProfile, len(ps.Profiles))}
	for i, profile := range ps.Profiles {
		out.Profiles[i] = CloneModelProfile(profile)
	}
	return out
}

// CloneModelProfile detaches every mutable map, pointer and slice before a managed edit or an exact before/after check.
func CloneModelProfile(p ModelProfile) ModelProfile {
	p.Purposes = maps.Clone(p.Purposes)
	if p.Launchers != nil {
		launchers := make(map[string]LauncherModels, len(p.Launchers))
		for name, fields := range p.Launchers {
			launchers[name] = CloneLauncherModels(fields)
		}
		p.Launchers = launchers
	}
	if p.Tiers != nil {
		tiers := make(map[string]ModelTier, len(p.Tiers))
		for name, tier := range p.Tiers {
			if tier.Host != nil {
				tier.Host = new(*tier.Host)
			}
			if tier.PipelineWorktree != nil {
				tier.PipelineWorktree = new(*tier.PipelineWorktree)
			}
			if tier.PipelineContract != nil {
				contract := *tier.PipelineContract
				tier.PipelineContract = &contract
			}
			tier.Candidates = slices.Clone(tier.Candidates)
			tier.Aliases = slices.Clone(tier.Aliases)
			tiers[name] = tier
		}
		p.Tiers = tiers
	}
	return p
}

func cloneProfileImage(img ModelProfileImage) ModelProfileImage {
	out := img
	if img.Purposes != nil {
		out.Purposes = maps.Clone(img.Purposes)
	}
	if img.Launchers != nil {
		out.Launchers = make(map[string]LauncherModels, len(img.Launchers))
		for name, m := range img.Launchers {
			out.Launchers[name] = CloneLauncherModels(m)
		}
	}
	return out
}

// RollbackStack returns the ordered rollback points (oldest first, newest last), reading legacy single-slot Previous
// when Rollbacks is empty.
func (st *ModelProfileState) RollbackStack() []ModelProfileImage {
	if len(st.Rollbacks) > 0 {
		out := make([]ModelProfileImage, len(st.Rollbacks))
		for i, img := range st.Rollbacks {
			out[i] = cloneProfileImage(img)
		}
		return out
	}
	if st.Previous != nil {
		return []ModelProfileImage{cloneProfileImage(*st.Previous)}
	}
	return nil
}

func (st *ModelProfileState) nextRollbackID() string {
	st.NextRollbackID++
	return strconv.FormatInt(st.NextRollbackID, 10)
}

func (st *ModelProfileState) SetRollbacks(stack []ModelProfileImage) {
	if n := len(stack) - MaxProfileRollbacks; n > 0 {
		stack = slices.Delete(stack, 0, n)
	}
	if len(stack) == 0 {
		st.Rollbacks = nil
		st.Previous = nil
		return
	}
	out := make([]ModelProfileImage, len(stack))
	for i, img := range stack {
		img = cloneProfileImage(img)
		if img.ID == "" {
			img.ID = st.nextRollbackID()
		}
		out[i] = img
	}
	st.Rollbacks = out
	top := cloneProfileImage(out[len(out)-1])
	st.Previous = &top
}

// pushRollback appends a new switch's before-image to the bounded rollback stack, clearing any redo entry so undo
// history stays strictly chronological across quick round-trip switches.
func (st *ModelProfileState) pushRollback(img ModelProfileImage) {
	stack := st.RollbackStack()
	stack = slices.DeleteFunc(stack, func(entry ModelProfileImage) bool { return entry.Redo })
	img = cloneProfileImage(img)
	img.Redo = false
	img.ID = st.nextRollbackID()
	stack = append(stack, img)
	st.SetRollbacks(stack)
}

// composeRollbackImage folds the delta images from the top of stack down to targetIdx into one atomic restore image
// matching the exact configuration before stack[targetIdx]'s switch.
func composeRollbackImage(stack []ModelProfileImage, targetIdx int) ModelProfileImage {
	target := stack[targetIdx]
	out := ModelProfileImage{
		ID:        target.ID,
		Profile:   target.Profile,
		At:        target.At,
		Purposes:  map[string]assistantwire.ModelBinding{},
		Launchers: map[string]LauncherModels{},
		Redo:      target.Redo,
	}
	for i := len(stack) - 1; i >= targetIdx; i-- {
		for cat, b := range stack[i].Purposes {
			out.Purposes[cat] = b
		}
		for name, m := range stack[i].Launchers {
			cur := out.Launchers[name]
			dst := LauncherModelFields(&cur, nil)
			for k, f := range LauncherModelFields(&m, nil) {
				if *f.Set != nil {
					*dst[k].Set = ProfileValue(**f.Set)
				}
			}
			out.Launchers[name] = cur
		}
	}
	return out
}

func rollbackEntryID(img ModelProfileImage) string {
	if img.ID != "" {
		return img.ID
	}
	return LegacyRollbackID
}

func findRollbackIndex(stack []ModelProfileImage, id string) int {
	if len(stack) == 0 {
		return -1
	}
	if id == "" {
		return len(stack) - 1
	}
	for i := len(stack) - 1; i >= 0; i-- {
		if rollbackEntryID(stack[i]) == id {
			return i
		}
	}
	return -1
}

// migratableProvider returns provider when it names a configured provider suitable for pinning a legacy model-only
// binding, or "" when no configured provider exists (for example an unconfigured legacy.* baseline with no BaseURL).
func (c *Component) migratableProvider(ctx context.Context, provider string) string {
	if provider == "" {
		return ""
	}
	if strings.HasPrefix(provider, "legacy.") && c.legacyModelConfig(ctx, provider).BaseURL == "" {
		return ""
	}
	return provider
}

// normalizeLegacyBinding keeps the legacy profile contract for model-only roots. Background children can
// override just the model while continuing to follow their parent's connection.
func (e modelEvaluator) normalizeLegacyBinding(id string, b assistantwire.ModelBinding) (assistantwire.ModelBinding, error) {
	if b.Provider != "" || b.Model == "" || backgroundModelChild(id) {
		return b, nil
	}
	provider, err := e.inheritedProvider(id)
	if err != nil {
		return b, err
	}
	b.Provider = e.c.migratableProvider(e.ctx, provider)
	return b, nil
}

// normalizeProfilePurposes preserves absent entries, explicit empty bindings, and effort-only bindings.
func (e modelEvaluator) normalizeProfilePurposes() (map[string]assistantwire.ModelBinding, error) {
	var out map[string]assistantwire.ModelBinding
	for _, id := range ModelCategoryIDs {
		b, ok := e.overlay[id]
		if !ok {
			continue
		}
		normalized, err := e.normalizeLegacyBinding(id, b)
		if err != nil {
			return nil, err
		}
		if normalized == b {
			continue
		}
		if out == nil {
			out = maps.Clone(e.overlay)
		}
		out[id] = normalized
	}
	if out == nil {
		return e.overlay, nil
	}
	return out, nil
}

func (st *ModelProfileState) clearActive() {
	if st.Active != "" {
		st.RoleRevision++
	}
	st.Active, st.At, st.By = "", time.Time{}, ProfileActor{}
}

func (st *ModelProfileState) record(e ModelProfileEvent) {
	st.Events = append(st.Events, e)
	if n := len(st.Events) - maxProfileEvents; n > 0 {
		st.Events = slices.Delete(st.Events, 0, n)
	}
}

var (
	ErrModelProfileNotFound    = i18n.Err("assistant-model_profiles.err_not_found")
	ErrModelProfileEmpty       = settings.ErrNoModelProfiles
	ErrModelProfileConflict    = i18n.Err("assistant-model_profiles.err_conflict")
	errModelProfileNoRollback  = i18n.Err("assistant-model_profiles.err_no_rollback")
	ErrModelProfileAtomicStore = i18n.Err("assistant-model_profiles.err_atomic_store")
)

// ---- what is stored ----

func (c *Component) ReadModelProfiles(ctx context.Context) (ModelProfiles, bool, error) {
	var ps ModelProfiles
	st := c.host.Store()
	if st == nil {
		return ps, false, i18n.Err("assistant-models.err_no_database")
	}
	ok, err := st.Setting(ctx, ModelProfilesKey, &ps)
	// The profile the main chat's new conversations start in is never a model profile's (#4633): one stored holding
	// it anyway is read without it, so it neither shows a change it cannot make nor fails checkModelProfile at a
	// switch or an edit, and the next write stores it clean.
	for i := range ps.Profiles {
		p := &ps.Profiles[i]
		for id, b := range p.Purposes {
			if b.ConfigDir != "" {
				b.ConfigDir = ""
				p.Purposes[id] = b
			}
		}
		migrateSeededTiers(p)
		p.DefaultRole = configuredRole(p.Tiers, p.DefaultRole)
	}
	return ps, ok, err
}

// seededTierNames are the two tiers Persona seeded under strength names before tiers were named by the kind of work
// (#14700), with the names they have now.
var seededTierNames = [][2]string{{"strong", "core"}, {"standard", "dev"}}

// seededTierAliases are the older names the seeded tier name answers to (strong for core, standard for dev), in a
// fresh slice. A capture gives them to the tiers it makes, as migrateSeededTiers gives them to a
// migrated tier, so a stored plan task, a start-defaults preset or an older client naming the old one resolves on
// every profile, whichever is in use.
func seededTierAliases(name string) []string {
	for _, names := range seededTierNames {
		if names[1] == name {
			return []string{names[0]}
		}
	}
	return nil
}

// migrateSeededTiers renames the two seeded tiers as p is read: strong to core, standard to dev, with the old name kept
// as an alias and nothing else changed, so a plan task, a start-defaults preset or an older client naming the old one
// resolves to the same launcher and model. The next write stores it. A tier the user made keeps its name, and so does
// a seeded one whose new name is taken.
func migrateSeededTiers(p *ModelProfile) {
	for _, names := range seededTierNames {
		from, to := names[0], names[1]
		t, ok := p.Tiers[from]
		if !ok {
			continue
		}
		if _, taken := p.LookupTier(to); taken {
			continue
		}
		tiers := maps.Clone(p.Tiers)
		delete(tiers, from)
		t.Aliases = append(slices.Clone(t.Aliases), from)
		t.Normalize()
		tiers[to] = t
		p.Tiers = tiers
		if string(p.DefaultRole) == from {
			p.DefaultRole = assistantwire.CollaborationRoleHandle(to)
		}
	}
}

func (c *Component) ReadModelProfileState(ctx context.Context) (ModelProfileState, error) {
	var state ModelProfileState
	st := c.host.Store()
	if st == nil {
		return state, i18n.Err("assistant-models.err_no_database")
	}
	_, err := st.Setting(ctx, ModelProfileStateKey, &state)
	return state, err
}

// putModelProfileSettings requires an atomic store: a failed write must leave every setting untouched.
func (c *Component) putModelProfileSettings(ctx context.Context, values map[string]any) error {
	for _, value := range values {
		if r, ok := value.(ModelRecord); ok {
			if err := checkExternalPurpose(r.Binding); err != nil {
				return err
			}
		}
	}
	st := c.host.Store()
	if st == nil {
		return i18n.Err("assistant-models.err_no_database")
	}
	if tx, ok := st.(interface {
		PutSettings(context.Context, map[string]any) error
	}); ok {
		if err := tx.PutSettings(ctx, values); err != nil {
			return err
		}
		c.onSettingsWritten(values)
		return nil
	}
	return ErrModelProfileAtomicStore
}

// ModelProfilesLocked reads the catalog (models.mu held). An unconfigured hub has the zero-value catalog.
func (c *Component) ModelProfilesLocked(ctx context.Context) (ModelProfiles, error) {
	if plan := OwnerProfilePlanFrom(ctx); plan != nil {
		if !plan.Loaded {
			ps, _, err := c.ReadModelProfiles(ctx)
			if err != nil {
				return ModelProfiles{}, err
			}
			plan.Profiles = cloneModelProfiles(ps)
			plan.Loaded = true
		}
		// Every preparation receives its own deep copy. Only an explicit planned
		// catalog write advances the shared batch snapshot.
		return cloneModelProfiles(plan.Profiles), nil
	}
	ps, _, err := c.ReadModelProfiles(ctx)
	return ps, err
}

// CaptureModels reads the current category and launcher settings and the live collaboration roles.
// The built-in supervision role always reads its own purpose binding.
func (c *Component) CaptureModels(ctx context.Context) (map[string]assistantwire.ModelBinding, map[string]LauncherModels, map[string]ModelTier, error) {
	return c.captureModelsWithOptions(ctx, false)
}

func (c *Component) captureModelsWithOptions(ctx context.Context, pinResolved bool) (map[string]assistantwire.ModelBinding, map[string]LauncherModels, map[string]ModelTier, error) {
	stored, err := c.ReadStoredLaunchers(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	ctx = WithManagedSnapshot(WithSettingsMemo(ctx), stored)
	var providers []ModelProvider
	if pinResolved {
		providers = c.ModelProviders(ctx)
	}
	purposes := map[string]assistantwire.ModelBinding{}
	used := map[string]bool{}
	tiers := map[string]ModelTier{}
	rolesEnabled := c.collaborationRolesEnabled(ctx)
	l := c.RequestCtxLang(ctx)
	for _, id := range ModelCategoryIDs {
		r, err := c.ModelRecord(ctx, id)
		if err != nil {
			return nil, nil, nil, err
		}
		effective, err := c.ResolveModelRecord(ctx, id, &r)
		if err != nil {
			return nil, nil, nil, err
		}
		b := r.Binding
		b.ConfigDir = ""
		if b.Provider == "" && b.Model != "" && !backgroundModelChild(id) {
			if provider := c.migratableProvider(ctx, effective.Provider); provider != "" {
				b.Provider = provider
			}
		}
		var resolvedModel, resolvedEffort string
		if pinResolved {
			resolvedModel, resolvedEffort = c.ResolveConcreteModelAndEffort(ctx, effective, true, stored)
			if slices.Contains(BackgroundModelGroupIDs, id) {
				if cfg, err := c.apiConfig(ctx, effective, false); err == nil && cfg.RunLauncher == "" {
					resolvedModel, resolvedEffort = cfg.Model, cfg.ReasoningEffort
				}
			}
			if b.Provider == "" && effective.Provider != "" {
				b.Provider = effective.Provider
			}
			if b.Model == "" && resolvedModel != "" {
				b.Model = resolvedModel
			}
			if b.Effort == "" && resolvedEffort != "" {
				p, err := c.ModelPurposeDef(ctx, id)
				if err != nil {
					return nil, nil, nil, err
				}
				levels := profilePurposeEffortLevels(p.Kind, effective.Provider, p.MachineID, stored,
					func(machine, name string) string { return c.profileShellAgent(ctx, machine, name) })
				if slices.Contains(levels, resolvedEffort) {
					b.Effort = resolvedEffort
				}
			}
			if proto.IsOrchestratorModelID(b.Model) {
				b.Effort = ""
				if p, err := c.ModelPurposeDef(ctx, id); err == nil {
					if rb := c.resolveBindingFacts(ctx, l, p.ID, p.Name, p.Kind, p.modelParent, p.MachineID, b, effective, "", false, providers, stored); rb != nil && rb.Orchestrator != nil {
						b.Orchestrator = rb.Orchestrator.Value()
					}
				}
			} else {
				b.Orchestrator = proto.OrchestratorConfig{}
			}
		}
		purposes[id] = b
		name, ok := strings.CutPrefix(effective.Provider, "launcher.")
		if !ok {
			continue
		}
		used[name] = true
		if rolesEnabled {
			continue
		}
		tier := map[string]string{"assistant": "core", "agent.new": "dev"}[id]
		if tier == "" {
			continue
		}
		model, effort, orch := effective.Model, effective.Effort, effective.Orchestrator
		if pinResolved {
			model, effort, orch = resolvedModel, cmp.Or(effective.Effort, resolvedEffort), b.Orchestrator
		} else if !proto.ValidModelID(model) {
			model = ""
		}
		if proto.IsOrchestratorModelID(model) {
			effort = ""
		} else if model != "" {
			orch = proto.OrchestratorConfig{}
		}
		tiers[tier] = ModelTier{Launcher: name, Model: model, Effort: effort, Orchestrator: orch,
			Description: i18n.T(l, "assistant-model_profiles.tier_"+tier), Aliases: seededTierAliases(tier)}
	}
	if rolesEnabled {
		profile, _, err := c.activeRoleCatalog(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		tiers = profile.Tiers
		delete(tiers, SuperviseRole)
	}
	for id, tier := range tiers {
		list := slices.Clone(tier.List())
		for i, candidate := range list {
			used[candidate.Launcher] = true
			if pinResolved && rolesEnabled {
				candidate.Model, candidate.Effort = c.ResolveConcreteModelAndEffort(ctx, bindingForTierCandidate(candidate), true, stored)
				list[i] = candidate
			}
		}
		if pinResolved && rolesEnabled {
			tier.Candidates = list
			tier.Normalize()
			tiers[id] = tier
		}
	}
	launchers := map[string]LauncherModels{}
	for _, l := range stored {
		if !used[l.Name] {
			continue
		}
		var m LauncherModels
		for _, f := range LauncherModelFields(&m, &l.ManagedLauncher) {
			if l.Kind == "api" && f.Name != "model" {
				continue
			}
			if *f.Launcher == "" && f.Name != "small_model" && strings.HasSuffix(f.Name, "_model") {
				continue
			}
			*f.Set = ProfileValue(*f.Launcher)
		}
		launchers[l.Name] = m
	}
	return purposes, launchers, tiers, nil
}

// ---- tiers ----

// withTier fills a start's launcher, model and effort from tier: what the start names itself wins, and the tier's
// model and effort go only with the tier's launcher.
func withTier(t ModelTier, launcher, model, effort *string) {
	if *launcher != "" && *launcher != t.Launcher {
		return
	}
	*launcher = t.Launcher
	if *model == "" {
		*model = t.Model
	}
	if *effort == "" {
		*effort = t.Effort
	}
}

type ownerProfilePlan struct {
	Loaded   bool          `json:"-"`
	Profiles ModelProfiles `json:"-"`
}

type ownerProfilePlanContextKey struct{}

func WithOwnerProfilePlan(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerProfilePlanContextKey{}, &ownerProfilePlan{})
}

func OwnerProfilePlanFrom(ctx context.Context) *ownerProfilePlan {
	plan, _ := ctx.Value(ownerProfilePlanContextKey{}).(*ownerProfilePlan)
	return plan
}

// ActiveModelProfile is the profile in use and its id: nil with "" when none is,
// nil with its id when it is gone (a rollback to a profile deleted since).
func (c *Component) ActiveModelProfile(ctx context.Context) (*ModelProfile, string, error) {
	ps, _, err := c.ReadModelProfiles(ctx)
	if err != nil {
		return nil, "", err
	}
	st, err := c.ReadModelProfileState(ctx)
	if err != nil {
		return nil, "", err
	}
	i := slices.IndexFunc(ps.Profiles, func(p ModelProfile) bool { return p.ID == st.Active })
	if st.Active == "" || i < 0 {
		return nil, st.Active, nil
	}
	return &ps.Profiles[i], st.Active, nil
}
