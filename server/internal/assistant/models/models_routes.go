package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// ModelPurpose is purpose id as Settings › Model configuration shows it: what it is set to, what it runs on, and how that stands.
func (c *Component) ModelPurpose(ctx context.Context, id string, providers []ModelProvider) (ModelPurpose, error) {
	p, err := c.ModelPurposeDef(ctx, id)
	if err != nil {
		return p, err
	}
	p, _, err = c.modelPurpose(ctx, p, providers)
	return p, err
}

func (c *Component) modelPurpose(ctx context.Context, p ModelPurpose, providers []ModelProvider) (ModelPurpose, modelEvaluation, error) {
	stored, known := c.StoredLaunchersKnown(ctx)
	if known {
		ctx = WithManagedSnapshot(ctx, stored)
	}
	e := c.modelEvaluator(ctx)
	resolution, err := e.evaluate(p, nil, nil)
	if err != nil {
		return p, resolution, err
	}
	return c.describeModelPurpose(ctx, p, providers, stored, resolution), resolution, nil
}

func (c *Component) describeModelPurpose(ctx context.Context, p ModelPurpose, providers []ModelProvider, stored []StoredLauncher, resolution modelEvaluation) ModelPurpose {
	id, recordID := p.ID, ModelRecordID(p)
	p.Launch = p.LaunchForm()
	r := resolution.record
	p.Override, p.Revision = r.Binding, r.Revision
	if c.poolPort != nil && poolPurpose(id) {
		p.Pool = r.Pool
	}
	readOnly := recordID != id
	if readOnly {
		p.Override = assistantwire.ModelBinding{}
	}
	p.Effective = resolution.effective
	if p.CanDisable = assistantwire.PurposeCanDisable(id); p.CanDisable {
		p.Disabled = c.PurposeDisabled(ctx, id)
	}
	p.InheritedFrom = inheritedLabel(c.RequestCtxLang(ctx), p, resolution, providers)
	if modelCandidatePurpose(p) && !readOnly {
		p.Candidates = c.purposeCandidates(ctx, p.ID, r.Candidates, p.Effective)
	}
	if launcherFallbackPurpose(p) && !readOnly {
		p.Fallbacks = c.visibleLauncherFallbacks(ctx, r.FallbackList())
	}
	if p.Kind == "api" && p.ID != PurposeReviewPlan {
		p.MachineID = c.host.Settings(ctx).machineID // where a launcher picked for it runs (models_run.go)
	}
	var roomHere []assistantwire.ConfiguredLauncher // the assistant's computer's launchers as last seen: what each runs there
	if p.ID == kb.PurposeMeetingRoom {
		roomHere = c.roomLaunchers(ctx, p.MachineID, "", false)
	}
	p.Fields = []string{"provider", "model"}
	p.ProviderIDs = c.purposeProviderIDs(p, providers, stored, roomHere)
	var effectiveProvider ModelProvider
	for _, v := range providers {
		if v.ID == p.Effective.Provider {
			effectiveProvider = v
			if p.Effective.Model == "" {
				p.Effective.Model = v.Model
			}
			if p.Kind == "api" && providerOffersAPIEffort(v) {
				p.Fields = append(p.Fields, "effort")
			}
		}
	}
	if p.Candidates != nil {
		for _, provider := range c.candidateProviders(ctx, p.Effective.Provider) {
			id := "launcher." + provider.Name
			if slices.Contains(p.ProviderIDs, id) {
				p.Candidates.DirectProviderIDs = append(p.Candidates.DirectProviderIDs, id)
			}
		}
	}
	if p.Kind == "launcher" {
		p.Fields = append(p.Fields, "effort")
		if p.ID != kb.PurposeMeetingRoom && p.ID != PurposeReviewCode {
			p.Fields = append(p.Fields, "permission_mode")
		}
	}
	if len(p.ConfigDirs) > 0 {
		p.Fields = append(p.Fields, "config_dir")
	}
	l := c.RequestCtxLang(ctx)
	p.APIWarning = c.BindingAPIWarning(ctx, p.Kind, p.Effective)
	p.Status = ModelUnverified
	if room := roomNotClaudeStatus(l, p, providers, stored, roomHere); room != "" {
		p.Status = room // it follows a main chat on Codex, say: no room starts until a Claude Code launcher is picked here
	} else if scope := c.purposeScopeStatus(ctx, l, p.Effective.Provider, p.MachineID); p.Kind == "launcher" && scope != "" {
		p.Status = scope // the provider is out of the main chat's computer's scope: why it does not run there
	} else if (p.ID == PurposeReviewCode || p.ID == PurposeReviewPlan) && p.Effective.Provider == "" {
		p.Status = ModelUnverified
	} else if !slices.Contains(p.ProviderIDs, p.Effective.Provider) && !c.purposeMachineOffers(ctx, p) {
		// The provider list leaves out a runtime's launchers: one the machine's picker offers for this headless purpose
		// is not incompatible (#11772). Distinguish genuine type/capability incompatibility from a compatible launcher
		// that is merely absent on an offline or different machine.
		typeCompatible, incompatible := c.purposeEffectiveCompatibility(ctx, p, providers, stored)
		d, hasDevice := c.host.Device(ctx, p.MachineID)
		if p.Kind == "launcher" && typeCompatible && hasDevice && !d.Online {
			p.Status = Mc(l, "status_machine_offline")
		} else if incompatible && p.ID == PurposeAgent {
			p.Status = c.inboxIncompatibleStatus(ctx, l, p, providers)
			p.ProviderIncompatible = true
		} else if incompatible && p.ID == PurposeLarkAgent {
			p.Status = c.larkAgentIncompatibleStatus(ctx, l, p, providers)
			p.ProviderIncompatible = true
		} else {
			p.Status = Mc(l, "status_provider_incompatible")
			if incompatible && headlessPurpose(p) {
				p.ProviderIncompatible = true
			}
			if p.Kind == "api" && strings.HasPrefix(p.Effective.Provider, "legacy.") && c.legacyModelConfig(ctx, p.Effective.Provider).BaseURL == "" {
				p.Status = Mc(l, c.NoAPIStatus(ctx))
			}
		}
	} else if p.Kind == "api" {
		config, e := c.ApiConfig(ctx, p.Effective)
		_, snapshot := inheritanceSnapshotFrom(ctx)
		hasKey := config.APIKey != "" || config.APIKeyFile != ""
		if snapshot && config.BaseURL != "" {
			hasKey, _ = c.hasSavedAPIKey(ctx, effectiveProvider, config.ViaMachine)
		}
		switch {
		case config.RunLauncher != "": // the launcher's own model when none is chosen
			if e != nil {
				p.Status = i18n.Localize(e, l) // no main chat computer
			} else if d, ok := c.host.Device(ctx, config.ViaMachine); ok && !d.Online {
				p.Status = Mc(l, "status_machine_offline")
			}
		case effectiveProvider.Kind == proto.KindFallback:
			if e != nil {
				p.Status = i18n.Localize(e, l)
			} else if pause := ai.HeldActive(config); pause != nil {
				p.Status, p.Limit = pause.Text(), pause
			}
		case p.Effective.Model == "":
			p.Status = Mc(l, "status_no_model")
		case e != nil:
			p.Status = i18n.Localize(e, l)
		case !hasKey:
			p.Status = Mc(l, "status_no_credentials")
		default:
			if pause := ai.Held(config); pause != nil {
				p.Status, p.Limit = pause.Text(), pause
			}
		}
		if circuit := c.circuitFor(ctx, p, config); circuit != nil {
			p.Circuit = circuit
			if p.Status == ModelUnverified {
				switch circuit.State {
				case assistantwire.PurposeCircuitHalfOpen:
					p.Status = Mc(l, "status_circuit_half_open", i18n.Args{
						"failures": circuit.WindowFailures, "calls": circuit.WindowCalls,
					})
				case assistantwire.PurposeCircuitOpen:
					untilText := "-"
					if !circuit.OpenUntil.IsZero() {
						untilText = circuit.OpenUntil.In(c.host.Location(ctx)).Format("15:04")
					}
					if circuit.ActiveFallback != "" {
						p.Status = Mc(l, "status_circuit_open_fallback", i18n.Args{
							"failures": circuit.WindowFailures, "calls": circuit.WindowCalls,
							"fallback": circuit.ActiveFallback, "until": untilText,
						})
					} else {
						p.Status = Mc(l, "status_circuit_open", i18n.Args{
							"failures": circuit.WindowFailures, "calls": circuit.WindowCalls,
							"until": untilText,
						})
					}
				}
			}
		}
	} else if p.Kind == "plugin" {
		for _, provider := range providers {
			if provider.ID == p.Effective.Provider && provider.Status != "" {
				p.Status = provider.Status
				break
			}
		}
	} else if p.Kind == "launcher" {
		if p.MachineID != "" {
			if d, ok := c.host.Device(ctx, p.MachineID); ok {
				if !d.Online {
					p.Status = Mc(l, "status_machine_offline")
				} else if d.Version != "" && !d.ModelConfiguration {
					p.Status = Mc(l, "status_node_outdated")
				}
			}
		}
		backupChain := c.launcherFallbackChain(ctx, p, r)
		var excludedModels []string
		for _, fb := range backupChain {
			if fb.Provider == p.Effective.Provider && fb.Model != "" {
				excludedModels = append(excludedModels, fb.Model)
			}
		}
		for _, fb := range r.FallbackList() {
			if fb.Provider == p.Effective.Provider && fb.Model != "" && !slices.Contains(excludedModels, fb.Model) {
				excludedModels = append(excludedModels, fb.Model)
			}
		}
		circuit := c.purposeHealth.LauncherPurposeSnapshot(p.ID, p.Effective.Provider, p.Effective.Model, excludedModels...)
		if circuit == nil && resolution.effective.Model == "" && p.Effective.Model != "" {
			circuit = c.purposeHealth.LauncherPurposeSnapshot(p.ID, p.Effective.Provider, "", excludedModels...)
		}
		if circuit != nil {
			p.Circuit = circuit
			if p.Status == ModelUnverified && len(backupChain) > 0 {
				switch circuit.State {
				case assistantwire.PurposeCircuitHalfOpen:
					p.Status = Mc(l, "status_circuit_half_open", i18n.Args{
						"failures": circuit.WindowFailures, "calls": circuit.WindowCalls,
					})
				case assistantwire.PurposeCircuitOpen:
					untilText := "-"
					if !circuit.OpenUntil.IsZero() {
						untilText = circuit.OpenUntil.In(c.host.Location(ctx)).Format("15:04")
					}
					if circuit.ActiveFallback != "" {
						p.Status = Mc(l, "status_circuit_open_fallback", i18n.Args{
							"failures": circuit.WindowFailures, "calls": circuit.WindowCalls,
							"fallback": circuit.ActiveFallback, "until": untilText,
						})
					} else {
						p.Status = Mc(l, "status_circuit_open", i18n.Args{
							"failures": circuit.WindowFailures, "calls": circuit.WindowCalls,
							"until": untilText,
						})
					}
				}
			}
		}
	}
	if p.Disabled { // switched off (triage_operations.go): nothing runs, so no warning about how it would run
		p.Status, p.Limit, p.Circuit, p.APIWarning = ModelUnverified, nil, nil, ""
	}
	if readOnly {
		p.Fields = []string{}
		for _, category := range ModelPurposes {
			if category.ID == recordID {
				p.InheritedFrom = PurposeName(l, category.ID)
				break
			}
		}
	}
	p.EffectiveResolved = c.resolvePurposeBinding(ctx, l, p, providers, stored)
	p.EffectivePermission = c.resolvePurposePermission(ctx, l, p, resolution.permissionBase, providers, stored)
	return p
}

func providerOffersAPIEffort(p ModelProvider) bool {
	return MessagesAPI(p.API) || p.API == "responses" || p.API == "chat"
}

func (c *Component) purposeProviderIDs(p ModelPurpose, providers []ModelProvider, stored []StoredLauncher, roomHere []assistantwire.ConfiguredLauncher) []string {
	ids := []string{}
	for _, v := range providers {
		if v.Kind == proto.KindFallback {
			if c.fallbackProviderCompatibleWith(p, v, providers, stored, roomHere, false) {
				ids = append(ids, v.ID)
			}
			continue
		}
		if p.ID == kb.PurposeMeetingRoom { // Claude Code or opt-in verified GuestIsolation runtime on the assistant's computer.
			here, ok, isolatedRuntime := onRoomMachine(v, stored, roomHere)
			if !ok {
				continue
			}
			if isolatedRuntime {
				here.guestMachines = []string{cmp.Or(p.MachineID, "_")}
				here.Agent = ""
			}
			v = here
		}
		if c.ModelProviderCompatible(p, v, stored) {
			ids = append(ids, v.ID)
		}
	}
	return ids
}

// purposeEffectiveCompatibility classifies an unoffered effective provider on p into:
// - genuinely incompatible by type or capabilities (incompatible == true),
// - type-compatible with p but absent from p.MachineID or waiting on an offline machine (typeCompatible == true),
// - or missing/unknown (both false).
func (c *Component) purposeEffectiveCompatibility(ctx context.Context, p ModelPurpose, providers []ModelProvider, stored []StoredLauncher) (typeCompatible, incompatible bool) {
	if p.Effective.Provider == "" {
		return false, false
	}
	for _, v := range providers {
		if v.ID == p.Effective.Provider {
			if c.purposeProviderTypeCompatible(p, v, stored) {
				return true, false
			}
			return false, true
		}
	}
	name, ok := strings.CutPrefix(p.Effective.Provider, "launcher.")
	if !ok || name == "" {
		return false, false
	}
	if proto.IsExternalLauncher(name) {
		return false, true
	}
	snapshot, _ := c.ZshrcLaunchersLastSeen(ctx)
	checkMachine := func(machineID string, seen []proto.Launcher) (found, compat bool) {
		picker := c.pickerLaunchersSeen(WithUnhidden(ctx, name), machineID, seen, false)
		idx := slices.IndexFunc(picker, func(l assistantwire.ConfiguredLauncher) bool { return l.Name == name })
		if idx < 0 {
			return false, false
		}
		target := p
		target.MachineID = machineID
		return true, c.ModelLauncherCompatible(target, picker[idx], stored)
	}
	checked := map[string]bool{}
	if p.MachineID != "" {
		checked[p.MachineID] = true
		var seen []proto.Launcher
		for _, m := range snapshot {
			if m.MachineID == p.MachineID {
				seen = m.Launchers
				break
			}
		}
		if found, compat := checkMachine(p.MachineID, seen); found {
			return compat, !compat
		}
	}
	sawAny := false
	for _, m := range snapshot {
		if checked[m.MachineID] {
			continue
		}
		checked[m.MachineID] = true
		if found, compat := checkMachine(m.MachineID, m.Launchers); found {
			sawAny = true
			if compat {
				return true, false
			}
		}
	}
	for machineID := range c.host.Hello(ctx).Models.Launchers {
		if checked[machineID] {
			continue
		}
		checked[machineID] = true
		if found, compat := checkMachine(machineID, nil); found {
			sawAny = true
			if compat {
				return true, false
			}
		}
	}
	if sawAny {
		return false, true
	}
	return false, false
}

func (c *Component) launcherStatusLabel(ctx context.Context, machine, providerID string, providers []ModelProvider) string {
	for _, v := range providers {
		if v.ID == providerID {
			return cmp.Or(v.Name, strings.TrimPrefix(v.ID, "launcher."), v.ID)
		}
	}
	name, ok := strings.CutPrefix(providerID, "launcher.")
	if ok {
		snapshot, _ := c.ZshrcLaunchersLastSeen(ctx)
		if machine != "" {
			for _, m := range snapshot {
				if m.MachineID != machine {
					continue
				}
				for _, l := range m.Launchers {
					if l.Name == name {
						return cmp.Or(l.DisplayName, l.Name)
					}
				}
			}
		}
		for _, m := range snapshot {
			for _, l := range m.Launchers {
				if l.Name == name {
					return cmp.Or(l.DisplayName, l.Name)
				}
			}
		}
	}
	return cmp.Or(name, providerID)
}

func (c *Component) inboxIncompatibleStatus(ctx context.Context, l i18n.Lang, p ModelPurpose, providers []ModelProvider) string {
	if p.Effective.Provider == "" {
		return Mc(l, "status_provider_incompatible")
	}
	return Mc(l, "status_inbox_agent_incompatible", i18n.Args{"launcher": c.launcherStatusLabel(ctx, p.MachineID, p.Effective.Provider, providers)})
}

func (c *Component) larkAgentIncompatibleStatus(ctx context.Context, l i18n.Lang, p ModelPurpose, providers []ModelProvider) string {
	if p.Effective.Provider == "" {
		return Mc(l, "status_provider_incompatible")
	}
	return Mc(l, "status_lark_agent_incompatible", i18n.Args{"launcher": c.launcherStatusLabel(ctx, p.MachineID, p.Effective.Provider, providers)})
}

func (c *Component) ModelConfigRoutes() {
	c.host.Handle("GET /api/v1/model-config/catalog", c.serveExtensionModelCatalog)
	c.host.Handle("GET /api/v1/model-config", func(w http.ResponseWriter, r *http.Request) {
		// Every purpose shares the provider list, settings reads and device inventory.
		ctx := c.host.WithRequestDeviceMemo(r.Context())
		if r.URL.Query().Get("view") == "inheritance" {
			c.serveInheritanceCatalog(c.withInheritanceSnapshot(ctx), w)
			return
		}
		ctx = withLocalDefaultProbe(ctx)
		providers := c.ModelProviders(ctx)
		purposes := []ModelPurpose{}
		for _, id := range ModelConfigIDs {
			p, err := c.ModelPurpose(ctx, id, providers)
			if err != nil {
				apierr.Write(w, 500, err)
				return
			}
			purposes = append(purposes, p)
		}
		// The extensions' own (model_rpc.go), after the categories: each with its own record, like Lark /agent.
		for _, x := range c.ModelExtensions(ctx) {
			p, err := c.ModelPurpose(ctx, assistantwire.ExtensionPurposePrefix+x.StorageKey(), providers)
			if err != nil {
				apierr.Write(w, 500, err)
				return
			}
			purposes = append(purposes, p)
		}
		c.addModelUsage(ctx, purposes)
		apierr.WriteJSON(w, map[string]any{
			"purposes":                purposes,
			"providers":               providers,
			"default_permission_mode": c.host.Settings(ctx).defaultPermissionMode,
		})
	})
	detail := func(ctx context.Context, w http.ResponseWriter, r *http.Request) {
		providers := c.ModelProviders(ctx)
		p, err := c.ModelPurposeDef(ctx, r.PathValue("id"))
		var evaluated modelEvaluation
		if err == nil {
			p, evaluated, err = c.modelPurpose(ctx, p, providers)
		}
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, ErrModelPurposeNotFound) {
				status = http.StatusNotFound
			}
			apierr.Write(w, status, err)
			return
		}
		if r.Method == http.MethodGet {
			_, snapshotOnly := inheritanceSnapshotFrom(ctx)
			if !snapshotOnly {
				ctx = c.withInheritanceSnapshot(ctx)
				// The legacy fields can open credentials or discover a task's launcher. The reset preview uses
				// the same saved facts as the inheritance catalog, including for the baseline's model policy.
				evaluated, err = c.modelEvaluator(ctx).evaluate(p, nil, nil)
				if err != nil {
					apierr.Write(w, http.StatusInternalServerError, err)
					return
				}
			}
			p.Inheritance = c.purposeInheritance(ctx, p, evaluated, providers)
		}
		apierr.WriteJSON(w, map[string]any{
			"purpose":                 p,
			"providers":               providers,
			"default_permission_mode": c.host.Settings(ctx).defaultPermissionMode,
		})
	}
	c.host.Handle("GET /api/v1/model-config/purposes/{id}", func(w http.ResponseWriter, r *http.Request) {
		ctx := c.host.WithRequestDeviceMemo(r.Context())
		if r.URL.Query().Get("view") == "inheritance" {
			ctx = c.withInheritanceSnapshot(ctx)
		} else {
			// Keep the existing detail fields' local default and launcher discovery for older clients.
			ctx = withLocalDefaultProbe(ctx)
		}
		detail(ctx, w, r)
	})
	c.host.Handle("GET /api/v1/model-config/providers/{id}/models", c.providerModels)
	// Both verbs keep sparse updates and the same revision-checked write path.
	update := func(w http.ResponseWriter, r *http.Request) {
		var in ModelPatch
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			apierr.Write(w, 400, err)
			return
		}
		if in.Revision == nil || *in.Revision < 0 {
			apierr.Write(w, 400, i18n.Err("assistant-models.err_revision_required"))
			return
		}
		ctx, id := r.Context(), r.PathValue("id")
		superviseChanged := false
		defer func() {
			if superviseChanged {
				c.host.ProfileChanged(ctx)
				state, _ := c.ReadModelProfileState(ctx)
				c.ProfileEvent(ctx, state.Active)
			}
		}()
		c.models.Mu.Lock()
		defer c.models.Mu.Unlock()
		freshCtx, err := c.withFreshManagedSnapshot(ctx)
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		ctx = freshCtx
		providers := c.ModelProviders(ctx)
		p, err := c.ModelPurpose(ctx, id, providers)
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, ErrModelPurposeNotFound) {
				status = http.StatusNotFound
			}
			apierr.Write(w, status, err)
			return
		}
		if len(p.Fields) == 0 {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-models.err_purpose_readonly"))
			return
		}
		if p.Revision != *in.Revision {
			apierr.Write(w, 409, ErrModelConflict)
			return
		}
		if in.ConfigDir != nil && string(in.ConfigDir) != "null" && len(p.ConfigDirs) == 0 {
			apierr.Write(w, 400, i18n.Err("assistant-models.err_config_dir_assistant_only"))
			return
		}
		if in.PermissionMode != nil && string(in.PermissionMode) != "null" {
			if p.Kind != "launcher" {
				apierr.Write(w, 400, i18n.Err("assistant-models.err_permission_mode_launcher_only"))
				return
			}
			if p.ID == kb.PurposeMeetingRoom {
				apierr.Write(w, 400, i18n.Err("assistant-models.err_permission_mode_meeting_room"))
				return
			}
			if p.ID == PurposeReviewCode {
				apierr.Write(w, 400, i18n.Err("assistant-models.err_permission_mode_review_code"))
				return
			}
		}
		b, err := PatchModel(p.Override, in)
		if err != nil {
			apierr.Write(w, 400, err)
			return
		}
		var candidates *CandidateSetting
		if in.Candidates != nil {
			if candidates, err = c.patchCandidates(ctx, p, in.Candidates); err != nil {
				apierr.Write(w, 400, err)
				return
			}
		}
		if in.Fallbacks != nil && !launcherFallbackPurpose(p) {
			apierr.Write(w, 400, i18n.Err("assistant-models.err_field_invalid"))
			return
		}
		var disable *bool
		if in.Disabled != nil {
			var v bool
			if string(in.Disabled) != "null" {
				if err := json.Unmarshal(in.Disabled, &v); err != nil {
					apierr.Write(w, 400, i18n.Err("assistant-models.err_disabled_type"))
					return
				}
			}
			if v && !assistantwire.PurposeCanDisable(id) {
				apierr.Write(w, 400, i18n.Err("assistant-models.err_cannot_disable"))
				return
			}
			disable = &v
		}
		var poolPatch *proto.ExecutionPoolID
		if in.Pool != nil {
			if poolPatch, err = c.patchPurposePool(ctx, id, in.Pool); err != nil {
				apierr.Write(w, 400, err)
				return
			}
		}
		// A request that only switches the use off or on saves the record as it is, unchecked: a connection removed since
		// the record was saved must not keep the owner from switching it off.
		switchOnly := disable != nil && b == p.Override && in.Candidates == nil && in.Fallbacks == nil && poolPatch == nil
		var effective assistantwire.ModelBinding
		if !switchOnly {
			var refused bool
			effective, refused = c.refuseModelEdit(ctx, w, p, in, b, providers)
			if refused {
				return
			}
		}
		var fallbacks []assistantwire.PurposeFallbackBinding
		setFallbacks := in.Fallbacks != nil
		if in.Fallbacks != nil {
			if fallbacks, err = c.patchLauncherFallbacks(ctx, p, effective, providers, in.Fallbacks); err != nil {
				apierr.Write(w, 400, err)
				return
			}
		} else if !switchOnly && launcherFallbackPurpose(p) {
			fallbacks, setFallbacks = c.reconcileSparseLauncherFallbacks(ctx, id, effective, providers)
		}
		if err = c.writeModelRecordSwitch(ctx, id, p.Revision, b, candidates, in.Candidates != nil, fallbacks, setFallbacks, poolPatch, disable); err != nil {
			status := 500
			if errors.Is(err, ErrModelConflict) {
				status = 409
			}
			apierr.Write(w, status, err)
			return
		}
		if id == PurposeReviewPlan {
			c.host.ProfileChanged(ctx)
		}
		superviseChanged = id == PurposeSupervise
		// Read the saved settings with a memo created after the write.
		detail(WithSettingsMemo(ctx), w, r)
	}
	c.host.Handle("PATCH /api/v1/model-config/purposes/{id}", update)
	c.host.Handle("PUT /api/v1/model-config/purposes/{id}", update)
	c.host.Handle(assistantwire.RouteModelOverrideReset, c.serveOverrideReset)
	c.host.Handle(assistantwire.RouteModelOverrideRestore, c.serveOverrideRestore)
	c.host.Handle(assistantwire.RouteModelSwitchAll, c.serveSwitchAll)
	c.host.Handle(assistantwire.RouteModelSwitchSources, c.serveSwitchSources)
	c.host.Handle(assistantwire.RouteModelConversationPicks, c.serveConversationPicks)
	c.host.Handle(assistantwire.RouteModelDirectionPins, c.serveDirectionPins)
	c.host.Handle(assistantwire.RouteModelDirectionPinPut, c.serveDirectionPinPut)
	c.host.Handle(assistantwire.RouteModelDirectionPinDelete, c.serveDirectionPinDelete)
	c.registerTerminalCooldownRoutes()
}

// refuseModelEdit checks edit b of purpose p (the request in) before it is saved and writes the refusal; false when
// b may be saved, returning the post-edit effective binding. The caller holds models.Mu.
func (c *Component) refuseModelEdit(ctx context.Context, w http.ResponseWriter, p ModelPurpose, in ModelPatch, b assistantwire.ModelBinding, providers []ModelProvider) (assistantwire.ModelBinding, bool) {
	if p.Kind == "launcher" { // passed to an agent as --model: a model id (#1644)
		if err := CheckModelID(b.Model); err != nil {
			apierr.Write(w, 400, err)
			return assistantwire.ModelBinding{}, true
		}
	}
	effective, err := c.ResolveModelEdit(ctx, p, b)
	if err != nil {
		if !c.writeTriageError(ctx, w, err) {
			status := http.StatusInternalServerError
			if ExternalProvider(effective.Provider) {
				status = http.StatusBadRequest
			}
			apierr.Write(w, status, err)
		}
		return assistantwire.ModelBinding{}, true
	}
	if in.Effort != nil && string(in.Effort) != "null" && p.Kind == "api" {
		config, e := c.ApiConfig(ctx, effective)
		if e != nil {
			apierr.Write(w, 400, e)
			return assistantwire.ModelBinding{}, true
		}
		if !MessagesAPI(config.API) && config.API != "responses" && config.API != "chat" {
			apierr.Write(w, 400, i18n.Err("assistant-models.err_api_effort"))
			return assistantwire.ModelBinding{}, true
		}
	}
	clearsOverride := len(modelOverrideFields(p.Override)) != 0 && len(modelOverrideFields(b)) == 0
	switch {
	case clearsOverride:
		if err = c.validateClearedOverride(ctx, p, b, effective, providers); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return assistantwire.ModelBinding{}, true
		}
	case b != (assistantwire.ModelBinding{}):
		if err = c.ValidateModel(ctx, p, effective, providers); err != nil {
			if errors.Is(err, errOrchestratorOverride) {
				apierr.WriteCode(w, http.StatusBadRequest, proto.CodeOrchestratorOverrideUnsupported, err)
				return assistantwire.ModelBinding{}, true
			}
			apierr.Write(w, 400, err)
			return assistantwire.ModelBinding{}, true
		}
	}
	return effective, false
}
