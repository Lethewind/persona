package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/models/fallback"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

func (c *Component) LauncherRoutes() {
	c.host.Handle("GET /api/v1/launchers", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(devicelist.WithCachedDevices(r.Context()), LauncherSyncTimeout+5*time.Second)
		defer cancel()
		ctx = c.host.WithRequestDeviceMemo(ctx)
		extension := r.Header.Get(assistantwire.RoleHeader) == roleExtension
		// Only Connections asks for the live, machine-scoped inventory. Its rows
		// never go through the legacy launcher detail or mutation APIs.
		type runtimeConnection struct {
			MachineID   string `json:"machine_id"`
			MachineName string `json:"machine_name"`
			Runtime     string `json:"runtime"`
			Name        string `json:"name"`
			DisplayName string `json:"display_name,omitempty"`
			Agent       string `json:"agent,omitempty"`
			Assistant   bool   `json:"assistant"`
			AgentStart  bool   `json:"agent_start"`
			SingleCall  bool   `json:"single_call"`
		}
		var runtimeResults chan []runtimeConnection
		var runtimeReads int
		if assistantPickerFullRequest(r) && r.URL.Query().Get("runtime_sources") == "1" {
			devices := c.host.DeviceList(ctx)
			runtimeResults = make(chan []runtimeConnection, len(devices))
			for _, d := range devices {
				if !d.Online || d.ExternalInventory {
					continue
				}
				runtimeReads++
				go func(ctx context.Context) {
					sources, err := c.runtimeModelSources(ctx, d.ID)
					var rows []runtimeConnection
					if err == nil {
						for _, s := range sources {
							rows = append(rows, runtimeConnection{
								MachineID: d.ID, MachineName: d.Name, Runtime: s.Source,
								Name: s.Name, DisplayName: s.DisplayName, Agent: cmp.Or(s.AgentType, s.Agent),
								Assistant: s.Assistant, AgentStart: s.AgentStart, SingleCall: s.ModelRun,
							})
						}
					}
					runtimeResults <- rows
				}(ctx)
			}
		}
		// A last-seen snapshot answers at once; a first-ever list still fills before it answers.
		zshrc, cached := c.ZshrcLaunchersLastSeen(ctx)
		if cached {
			c.RefreshZshrcLaunchers(ctx)
		} else {
			ctx, _ = devicelist.LiveContext(ctx)
			zshrc = c.ZshrcLaunchers(ctx, true)
		}
		views := c.withKeyMachines(ctx, c.launcherViewsFrom(ctx, zshrc, c.StoredLaunchers(ctx), !extension))
		if r.URL.Query().Get("same_name") != "1" {
			stored := c.StoredLaunchers(ctx)
			views = slices.DeleteFunc(views, func(v LauncherView) bool { return ownUnderRegisteredName(stored, v.Name, v.Source) })
		}
		if b, ok := c.builtinClaude(ctx, zshrc); ok {
			views = append(views, b)
		}
		if extension {
			// The named launchers.read scope's redacted selector view; "sync" names machines, shells and rc files, so
			// it stays with full credentials (extwire/launchers_scopes.go).
			apierr.WriteJSON(w, map[string]any{"launchers": launchersForExtension(views)})
			return
		}
		if views == nil {
			views = []LauncherView{} // No launchers is an empty list, never null (#28600).
		}
		result := map[string]any{"launchers": views, "sync": launcherSyncList(zshrc)}
		if runtimeResults != nil {
			rows := []runtimeConnection{}
		collect:
			for range runtimeReads {
				select {
				case next := <-runtimeResults:
					rows = append(rows, next...)
				case <-ctx.Done():
					break collect
				}
			}
			slices.SortFunc(rows, func(a, b runtimeConnection) int {
				return cmp.Or(cmp.Compare(a.MachineName, b.MachineName), cmp.Compare(a.MachineID, b.MachineID),
					cmp.Compare(a.Runtime, b.Runtime), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Agent, b.Agent))
			})
			result["runtime_sources"] = rows
		}
		apierr.WriteJSON(w, result)
	})
	c.host.Handle("GET /api/v1/launchers/{name}", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		name := r.PathValue("name")
		// ?machine=<id>: the launcher that computer runs by this name. A local one stored for other computers is not it.
		machine := r.URL.Query().Get("machine")
		stored, isStored := c.ManagedNamed(ctx, name)
		own := isStored && !c.RegisteredOn(stored, machine)
		if isStored && !own {
			c.writeGatewayLauncherView(w, ctx, stored, false)
			return
		}
		if b, ok := c.builtinClaude(ctx, c.ZshrcLaunchers(ctx, false)); ok && name == b.Name {
			apierr.WriteJSON(w, map[string]any{"launcher": b})
			return
		}
		for _, v := range c.withKeyMachines(ctx, c.LauncherViews(ctx)) {
			if v.Name != name || own && (compat.Source(v.Source) == "persona" || !slices.Contains(v.Machines, machine)) {
				continue
			}
			if MachineSource(v.Source) {
				// Every machine at once, the text and the probe apart: a launcher that fetches a token first is slow to
				// probe (the node allows 15 s), and its text should still show.
				v.Definitions, v.Details = map[string]string{}, map[string]proto.LauncherDetail{}
				var mu sync.Mutex
				var wg sync.WaitGroup
				for _, id := range v.Machines {
					wg.Add(2)
					go func() {
						defer wg.Done()
						var res struct {
							Definition string `json:"definition"`
						}
						if err := c.host.Call(ctx, id, assistantwire.DeviceLaunchersShow, map[string]any{"name": name}, &res); err == nil {
							mu.Lock()
							v.Definitions[id] = res.Definition
							mu.Unlock()
						}
					}()
					go func() {
						defer wg.Done()
						var res struct {
							Detail proto.LauncherDetail `json:"detail"`
						}
						if err := c.host.Call(ctx, id, assistantwire.DeviceLaunchersProbe, c.launcherParams(ctx, id, name, map[string]any{}), &res); err == nil {
							mu.Lock()
							v.Details[id] = res.Detail
							mu.Unlock()
						}
					}()
				}
				wg.Wait()
			} else if v.Source == "agy" || (v.Agent == "agy" && v.Source != "" && v.Source != "persona" && v.Source != "builtin") {
				v.Details = map[string]proto.LauncherDetail{}
				auth := "Antigravity OAuth (~/.gemini/antigravity-cli)"
				if v.Source != "agy" {
					auth = "Antigravity ACP (" + v.Source + ")"
				}
				for _, id := range v.Machines {
					l := c.RequestCtxLang(ctx)
					models := []proto.LauncherModel{{Role: i18n.T(l, "assistant-models_launchers.role_default"), Env: "agy acp", Model: v.Model}}
					if res, err := c.AskLauncherModels(ctx, id, name, false); err == nil && len(res.Models) > 0 {
						models = nil
						for _, am := range res.Models {
							role := i18n.T(l, "assistant-models_launchers.role_optional")
							if am.Default {
								role = i18n.T(l, "assistant-models_launchers.role_default")
							}
							models = append(models, proto.LauncherModel{Role: role, Env: am.ID, Model: am.Name})
						}
					}
					v.Details[id] = proto.LauncherDetail{
						Agent:  "agy",
						Auth:   auth,
						Models: models,
					}
				}
			}
			apierr.WriteJSON(w, map[string]any{"launcher": v})
			return
		}
		if machine != "" {
			d, hasDev := c.host.Device(ctx, machine)
			c.models.ZshrcMu.Lock()
			syncState := c.models.ZshrcSync[machine]
			c.models.ZshrcMu.Unlock()
			if (hasDev && !d.Online) || isReconnectingLauncherSync(syncState) {
				apierr.Call(w, ReconnectingLauncherErrorOn(textfmt.FirstNonEmpty(d.Name, syncState.Name, machine), apierr.ErrReconnecting))
				return
			}
		} else if reconnectingName, reconnecting := c.reconnectingLauncherMachine(ctx); reconnecting {
			apierr.Call(w, ReconnectingLauncherErrorOn(reconnectingName, apierr.ErrReconnecting))
			return
		}
		apierr.Write(w, http.StatusNotFound, errors.New("no such launcher"))
	})
	c.host.Handle("POST /api/v1/launchers", func(w http.ResponseWriter, r *http.Request) {
		var in LauncherInput
		if err := decodeBody(w, r, &in, 1<<20); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		ctx := r.Context()
		if err := c.presetFill(ctx, &in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		for _, id := range in.Assign {
			if !slices.Contains(AssignablePurposes, id) {
				apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-models_launchers.err_assign", i18n.Args{"purpose": strconv.Quote(id)}))
				return
			}
		}
		stored, err := c.ReadStoredLaunchers(ctx)
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		zshrc := c.ZshrcLaunchers(ctx, false)
		views := c.LauncherViewsFrom(ctx, zshrc, stored)
		taken := func(n string) bool {
			return slices.ContainsFunc(views, func(v LauncherView) bool { return v.Name == n })
		}
		if in.Name == "" && !in.local() {
			display := ""
			if in.DisplayName != nil {
				display = strings.TrimSpace(*in.DisplayName)
			}
			var n int
			if in.Preset != "" {
				in.Name, n = launcherNameFor(in.Preset, taken)
				if display == "" {
					d := c.presetDisplayName(ctx, in.Preset, n)
					in.DisplayName = &d
				}
			} else if in.Kind == proto.KindFallback {
				in.Name, n = customLauncherName(display, "fallback", taken)
				if display == "" {
					d := numberedName("Fallback", n)
					in.DisplayName = &d
				}
			} else {
				// Without a preset (launcher_auto_name, #5029): named after the display name, else after the gateway's
				// host, which then is the display name too.
				host := gatewayHost(strings.TrimSpace(in.BaseURL))
				in.Name, n = customLauncherName(display, host, taken)
				if display == "" && host != "" {
					d := numberedName(host, n)
					in.DisplayName = &d
				}
			}
		}
		if in.Kind == proto.KindFallback && in.Fallbacks == nil {
			empty := []proto.FallbackTarget{}
			in.Fallbacks = &empty
		}
		if err := in.Check(); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := c.checkScope(ctx, in.scopeInput); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := c.checkVia(in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		// The computer that is to run a local launcher is the owner's to name: a guess would run the program elsewhere.
		if in.local() && in.Share == nil {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-models_launchers.err_local_scope"))
			return
		}
		if in.local() && localNameTaken(zshrc, stored, in.Name) || !in.local() && taken(in.Name) {
			apierr.Write(w, http.StatusConflict, i18n.Err("assistant-models_launchers.err_name_taken", i18n.Args{"name": in.Name}))
			return
		}
		if err := c.sealKeyReferences(ctx, &in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		l, err := c.SaveLauncher(ctx, in, nil)
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, errGatewayKeyRequired) {
				status = http.StatusBadRequest
			}
			if errors.Is(err, ErrProxy) || errors.Is(err, ErrProxyCredentials) || errors.Is(err, ErrViaProxy) || errors.Is(err, errChatLaunchSettings) || errors.Is(err, errRuntimeHeaders) || errors.Is(err, errScopeEmpty) || errors.Is(err, fallback.ErrValidation) {
				status = http.StatusBadRequest
			}
			apierr.Write(w, status, err)
			return
		}
		out := map[string]any{"launcher": c.withKeyMachines(ctx, []LauncherView{c.launcherView(l)})[0]}
		if in.Assign != nil {
			assigned, kept := c.AssignIfDefault(ctx, LauncherProvider(l.Name), in.Assign)
			out["assigned"], out["kept"] = assigned, kept
		}
		apierr.WriteJSON(w, out)
	})
	c.host.Handle("PUT /api/v1/launchers/{name}", func(w http.ResponseWriter, r *http.Request) {
		var in LauncherInput
		if err := decodeBody(w, r, &in, 1<<20); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		in.Name = r.PathValue("name")
		stored, err := c.ReadStoredLaunchers(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		var old *StoredLauncher
		for _, l := range stored {
			if l.Name == in.Name {
				l := l
				old = &l
				break
			}
		}
		if old != nil && old.Local {
			if in.Local != nil && !*in.Local {
				apierr.Write(w, http.StatusBadRequest, errLocalChange)
				return
			}
			in.Local = &old.Local // an app from before the field edits it as what it is
		} else if old != nil && in.local() {
			apierr.Write(w, http.StatusBadRequest, errLocalChange)
			return
		}
		if old != nil && old.Kind == proto.KindFallback && in.Kind == "" {
			in.Kind = proto.KindFallback
		}
		if old != nil && in.Agent == "" && in.Kind != "api" && in.Kind != proto.KindFallback {
			in.Agent = old.Agent
		}
		if old != nil && in.Proxy != nil && !in.ProxyChanged && *in.Proxy == safeProxyForView(old.Proxy) {
			// An older client echoes the masked projection back. Treat that as "leave the stored proxy alone";
			// validation and applyProvider must not see the host-only spelling as a replacement.
			in.Proxy = nil
		}
		if old == nil && (in.DefaultPermissionMode != nil || !in.hasManagedPayload()) && c.isCursorLauncher(r.Context(), in.Name) {
			mode := c.CursorDefaultPermissionMode(r.Context())
			if in.DefaultPermissionMode != nil {
				var err error
				mode, err = c.SetCursorDefaultPermissionMode(r.Context(), *in.DefaultPermissionMode)
				if err != nil {
					apierr.Write(w, http.StatusBadRequest, err)
					return
				}
			}
			views := c.LauncherViewsFrom(r.Context(), c.ZshrcLaunchers(r.Context(), false), stored)
			for _, v := range views {
				if v.Name == in.Name {
					v.DefaultPermissionMode = mode
					apierr.WriteJSON(w, map[string]any{"launcher": v})
					return
				}
			}
			apierr.WriteJSON(w, map[string]any{"launcher": LauncherView{Name: in.Name, Agent: "cursor", DefaultPermissionMode: mode}})
			return
		}
		if err := in.Check(); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if old == nil {
			apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-models_launchers.err_not_managed"))
			return
		}
		if old.ChannelAlias != "" {
			apierr.Write(w, http.StatusBadRequest, errChannelAlias(*old))
			return
		}
		if err := c.checkScope(r.Context(), in.scopeInput); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := c.checkVia(in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := c.sealKeyReferences(r.Context(), &in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		saved, err := c.SaveLauncher(r.Context(), in, old)
		if err != nil {
			if c.writeTriageError(r.Context(), w, err) {
				return
			}
			status := http.StatusInternalServerError
			if errors.Is(err, errGatewayKeyRequired) {
				status = http.StatusBadRequest
			}
			if errors.Is(err, errChatProtocolChange) || errors.Is(err, ErrProxy) || errors.Is(err, ErrProxyCredentials) || errors.Is(err, ErrViaProxy) || errors.Is(err, errChatLaunchSettings) || errors.Is(err, errRuntimeHeaders) || errors.Is(err, errScopeEmpty) || errors.Is(err, fallback.ErrValidation) {
				status = http.StatusBadRequest
			}
			apierr.Write(w, status, err)
			return
		}
		if launcherSetupChanged(*old, saved) {
			c.forgetLauncherFailures(r.Context(), saved.Name)
		}
		apierr.WriteJSON(w, map[string]any{"launcher": c.withKeyMachines(r.Context(), []LauncherView{c.launcherView(saved)})[0]})
	})
	c.host.Handle("DELETE /api/v1/launchers/{name}", func(w http.ResponseWriter, r *http.Request) {
		ctx, name := r.Context(), r.PathValue("name")
		c.models.Mu.Lock()
		list, err := c.ReadStoredLaunchers(ctx)
		if err != nil {
			c.models.Mu.Unlock()
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		if i := slices.IndexFunc(list, func(l StoredLauncher) bool { return l.Name == name }); i >= 0 {
			if list[i].ChannelAlias != "" {
				c.models.Mu.Unlock()
				apierr.Write(w, http.StatusBadRequest, errChannelAlias(list[i]))
				return
			}
			// Check dependencies, delete and publish the confirmed snapshot under the configuration lock.
			hadReported := len(launcherReportedModels(list[i])) > 0
			uses, err := c.ProviderModelUses(WithManagedSnapshot(ctx, list), LauncherProvider(name))
			if err == nil && len(uses) == 0 {
				err = c.storeWithoutLauncher(ctx, list, i)
			}
			c.models.Mu.Unlock()
			if err != nil {
				apierr.Write(w, 500, err)
				return
			}
			if len(uses) > 0 {
				apierr.Write(w, 409, i18n.Err("assistant-models_launchers.err_in_use", i18n.Args{"uses": strings.Join(uses, i18n.T(c.RequestCtxLang(r.Context()), "assistant-models_launchers.list_sep"))}))
				return
			}
			c.forgetLauncherSecrets(name) // what was kept of its keys (launcher_secrets.go)
			c.invalidateGatewayModelRows(name)
			c.pruneRemovedLauncherPicks(ctx, func(_, launcher string) bool { return launcher == name })
			if hadReported {
				c.notifyReportedModelsChanged(ctx, name)
			}
			apierr.WriteJSON(w, map[string]any{"ok": true, "deleted": true})
			return
		}
		// an rc-file launcher, or plain claude (#4384): hidden in Persona, the file is not touched; a start that names it,
		// or a default that runs it, still runs it. The shared writer takes the same lock as imports and restores.
		c.models.Mu.Unlock()
		if err := c.updateHiddenLauncher(ctx, name, true); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, errHiddenLauncherName) {
				status = http.StatusBadRequest
			}
			apierr.Write(w, status, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true, "hidden": true})
	})
	// "Test": one real request through the launcher on a machine (default: the assistant's).
	c.host.Handle("POST /api/v1/launchers/{name}/check", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if proto.IsExternalLauncher(name) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("external-adapter.scope_required"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), LauncherCheckTimeout)
		defer cancel()
		provider := ModelProvider{ID: LauncherProvider(name), Kind: "launcher"}
		for _, l := range c.StoredLaunchers(ctx) {
			if l.Name == name && (l.Kind == "api" || l.Kind == proto.KindFallback) {
				provider.Kind, provider.Model = l.Kind, l.Model
				break
			}
		}
		machine, res, err := r.URL.Query().Get("machine"), proto.LauncherCheck{}, error(nil)
		if machine == "" {
			machine, err = c.localCheckMachine(ctx, name)
		}
		if err == nil {
			machine, res, err = c.CheckModelProvider(ctx, provider, machine, r.URL.Query().Get("purpose"))
		}
		if err != nil {
			if errors.Is(err, errNoLauncherCheckMachine) {
				apierr.Write(w, http.StatusBadRequest, err)
			} else {
				apierr.Call(w, err)
			}
			return
		}
		out := map[string]any{"check": res}
		if machine != "" {
			out["machine"] = machine
		}
		apierr.WriteJSON(w, out)
	})
	// "Refresh key": the provider extension is asked again for the launcher's keys that are references (the secret was
	// rotated in it); until then what is kept answers every use (launcher_secrets.go). Never a value in the answer.
	c.host.Handle("POST /api/v1/launchers/{name}/refresh-key", c.refreshLauncherKey)
	c.host.Handle("POST /api/v1/launchers/{name}/refresh-models", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		l, ok := c.ManagedNamed(ctx, r.PathValue("name"))
		if !ok || !canSyncGatewayModels(l) {
			apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-models_launchers.err_no_models"))
			return
		}
		c.writeGatewayLauncherView(w, ctx, l, true)
	})
	// What still names a launcher as its own (Model configuration's purposes, extensions' too, scheduled tasks, model
	// profiles and their tiers), in words, for the hide confirmation (#4661): hiding an rc-file launcher only takes it
	// out of the pickers, and these keep running on it.
	c.host.Handle("GET /api/v1/launchers/{name}/uses", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		f, err := c.ImportHideFacts(ctx, "", nil, c.StoredLaunchers(ctx))
		var uses []string
		if err == nil {
			uses, err = c.aliasUses(ctx, f, r.PathValue("name"))
		}
		if err != nil {
			apierr.Call(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"uses": append([]string{}, uses...)})
	})
	c.host.Handle("POST /api/v1/launchers/{name}/restore", func(w http.ResponseWriter, r *http.Request) {
		if err := c.updateHiddenLauncher(r.Context(), r.PathValue("name"), false); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, errHiddenLauncherName) {
				status = http.StatusBadRequest
			}
			apierr.Write(w, status, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true})
	})
}

// SessionLaunchers is the machine's launchers with the configured ones (hub.json machines[].launchers) applied: a
// configured launcher overrides the type, base URL and model of the one with its name, or adds a wrapper the node
// does not list. A launcher without a type gets the agent it was found to start, else one by its name.
func SessionLaunchers(discovered, configured []assistantwire.ConfiguredLauncher) []assistantwire.ConfiguredLauncher {
	list := append([]assistantwire.ConfiguredLauncher{}, discovered...)
	for _, override := range configured {
		if proto.IsExternalLauncher(override.Name) || override.Source == proto.ExternalLauncherSource {
			continue // only this machine's node may advertise an external target
		}
		found := false
		for i := range list {
			if list[i].Name == override.Name {
				if override.AgentType != "" {
					list[i].AgentType = override.AgentType
				}
				if override.BaseURL != "" {
					list[i].BaseURL = override.BaseURL
				}
				if override.Model != "" {
					list[i].Model = override.Model
				}
				found = true
				break
			}
		}
		if !found && override.Name != "" {
			list = append(list, override)
		}
	}
	for i := range list {
		if list[i].AgentType == "" {
			list[i].AgentType = cmp.Or(viewAgent(LauncherView{Name: list[i].Name, Agent: list[i].Agent}), "claude")
		}
	}
	return list
}

var ErrUnknownMachine = errors.New("unknown machine")

// PickerTier is one of the New Agent form's presets: a tier of the profile in use with a candidate this machine starts,
// shown on that candidate (the first one it has, in the tier's order; Candidate is its position, 0 the first).
type PickerTier struct {
	ModelTier
	Name           string   `json:"name"`
	Candidate      int      `json:"candidate,omitempty"`
	ResolvedModel  string   `json:"resolved_model,omitempty"`
	ResolvedEffort string   `json:"resolved_effort,omitempty"`
	FallbackModels []string `json:"fallback_models,omitempty"`
}

// PickerTiers are the live roles the New Agent form offers on a machine with these launchers, by name. Under an explicit ordered policy (or single-candidate tier) each is shown on its first candidate the
// machine has; under the default pace policy multi-candidate tiers align with pickTierCandidate's default priority
// (agy > Claude family > other non-Codex > Codex fallback). Tiers with no candidate the machine has (a direct API
// provider is in no machine's list) or whose latest check failed are omitted.
func (s *Component) PickerTiers(ctx context.Context, machine string, launchers []assistantwire.ConfiguredLauncher) (*ModelProfile, []PickerTier) {
	return s.pickerTiersForPurpose(ctx, machine, launchers, "")
}

func (s *Component) pickerTiersForPurpose(ctx context.Context, machine string, launchers []assistantwire.ConfiguredLauncher, purpose string) (*ModelProfile, []PickerTier) {
	p, err := s.ActiveTiers(ctx)
	if err != nil || p == nil {
		return nil, nil
	}
	hidden := s.HiddenLaunchers(ctx)
	stored := s.StoredLaunchers(ctx)
	decl := s.ExecDecl(ctx)
	agentByLauncher := make(map[string]string, len(launchers))
	for _, l := range launchers {
		if l.Name != "" && agentByLauncher[l.Name] == "" {
			agentByLauncher[l.Name] = cmp.Or(l.AgentType, l.Agent)
		}
	}
	type matchedCandidate struct {
		index int
		cand  TierCandidate
		agent string
	}
	var out []PickerTier
	for _, name := range slices.Sorted(maps.Keys(p.Tiers)) {
		t := p.Tiers[name]
		list := t.List()
		var matched []matchedCandidate
		for i, c := range list {
			if proto.IsExternalLauncher(c.Launcher) {
				continue
			}
			if agent, ok := agentByLauncher[c.Launcher]; ok {
				matched = append(matched, matchedCandidate{index: i, cand: c, agent: agent})
				if t.Policy() == CandidatePolicyOrdered || len(list) <= 1 {
					break
				}
				continue
			}
			if slices.Contains(hidden, c.Launcher) {
				if hiddenList, known, usable := s.hiddenLauncherInventory(ctx, machine, c.Launcher); usable { // hidden still runs (#4661)
					if purpose == PurposeAgent {
						if fit, _ := s.MainChatFit(context.WithValue(ctx, InboxAssistantFitKey{}, true), machine, c.Launcher); fit != MainChatFits {
							continue
						}
					}
					agent := s.CandidateAgentLookup(ctx, machine, hiddenList, known)(c.Launcher)
					matched = append(matched, matchedCandidate{index: i, cand: c, agent: agent})
					if t.Policy() == CandidatePolicyOrdered || len(list) <= 1 {
						break
					}
				}
			}
		}
		if len(matched) == 0 {
			continue
		}
		chosen := matched[0]
		if t.Policy() != CandidatePolicyOrdered && len(matched) > 1 {
			ordered := SelectReplacementCandidates(matched, func(m matchedCandidate) (string, string) {
				return m.cand.Launcher, m.agent
			}, IsRunbookOpsTier(name, t.Description))
			chosen = ordered[0]
		}
		resolvedModel, resolvedEffort := s.ResolveConcreteModelAndEffortOn(ctx, machine, bindingForTierCandidate(chosen.cand), true, stored)
		resolvedEffort = decl.tierDisplayEffort(machine, chosen.cand, resolvedModel, resolvedEffort)
		var fallbacks []string
		for i, c := range list {
			if i == chosen.index {
				continue
			}
			fbModel, fbEffort := s.ResolveConcreteModelAndEffortOn(ctx, machine, bindingForTierCandidate(c), true, stored)
			c.Effort = decl.tierDisplayEffort(machine, c, fbModel, fbEffort)
			if label := formatResolvedCandidateSummary(c, fbModel, c.Effort); label != "" {
				fallbacks = append(fallbacks, label)
			}
		}
		out = append(out, PickerTier{
			ModelTier:      t.On(chosen.cand),
			Name:           name,
			Candidate:      chosen.index,
			ResolvedModel:  cmp.Or(resolvedModel, chosen.cand.Model),
			ResolvedEffort: resolvedEffort,
			FallbackModels: fallbacks,
		})
	}
	return p, out
}

// hiddenUsable: machine has hidden launcher name (launchersHere, which a start goes by) and its latest check did not
// fail, as withHealth holds the visible ones.
func (c *Component) hiddenUsable(ctx context.Context, machine, name string) bool {
	_, _, usable := c.hiddenLauncherInventory(ctx, machine, name)
	return usable
}

// hiddenLauncherInventory retains the explicit-hidden read so candidate metadata can come from the same RPC.
func (c *Component) hiddenLauncherInventory(ctx context.Context, machine, name string) (list []proto.Launcher, known, usable bool) {
	if _, bad := c.LauncherUnusable(ctx, machine, name); bad {
		return nil, false, false
	}
	list, known = c.LaunchersHere(WithUnhidden(ctx, name), machine)
	return list, known, known && slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == name })
}

func queryRefresh(r *http.Request) bool {
	v := strings.TrimSpace(r.URL.Query().Get("refresh"))
	return v == "1" || strings.EqualFold(v, "true")
}

// MachineLauncherRoutes are "New Agent"'s pickers on one machine: its launchers with the agent each starts
// (sessionLaunchers), and a launcher's /model list (node/launcher_models.go; the node keeps a list 10 minutes,
// ?refresh=1 asks the CLI again) with the ids the user typed for it before (models_custom.go).
func (c *Component) MachineLauncherRoutes() {
	c.host.Handle("GET /api/v1/machines/{mid}/launchers", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		refresh := queryRefresh(r)
		if refresh {
			ctx, _ = devicelist.LiveContext(ctx)
		} else {
			ctx = devicelist.WithCachedDevices(ctx)
		}
		ctx = c.host.WithRequestDeviceMemo(ctx)
		mid := r.PathValue("mid")
		d, ok := c.host.Device(ctx, mid)
		if !ok {
			apierr.Write(w, http.StatusNotFound, ErrUnknownMachine)
			return
		}
		// New Agent lists what a start in its host can run (?host=, else the computer's default): where that is an
		// engine that runs only its own launchers (Paseo), its providers alone (#8140). The main chat's menu lists the
		// computer's own launchers: the assistant runs them on its command line, whatever the engine.
		purpose := r.URL.Query().Get("purpose")
		host := ""
		if purpose == "" || purpose == "agent.new" {
			host = AgentStartHost(d, r.URL.Query().Get("host"))
		}
		var list []assistantwire.ConfiguredLauncher
		var err error
		var unavailable []UnavailableLauncher
		var all []assistantwire.ConfiguredLauncher
		switch purpose {
		case "assistant", PurposeSupervise:
			if !d.ExternalInventory {
				// Own-service checks keep a slack past the shell's full sync timeout and the node's held list's slack.
				ctx = context.WithValue(ctx, PickerDiscoveryDeadline{}, time.Now().Add(LauncherSyncTimeout+2*PickerSlack()))
			}
			all, list, unavailable, err = c.AssistantPickerLaunchers(ctx, d, refresh, c.host.RequestLang(r))
		case "task":
			callCtx := ctx
			if refresh {
				callCtx = WithLauncherRefresh(ctx)
			}
			all, err = c.PickerLaunchersOn(callCtx, mid, "")
			if err == nil {
				list, err = c.AssistantLaunchersOf(ctx, mid, all)
				if err == nil {
					unavailable = c.mainChatUnavailable(ctx, mid, all, list, c.host.RequestLang(r))
				}
			}
		case PurposeAgent:
			callCtx := ctx
			if refresh {
				callCtx = WithLauncherRefresh(ctx)
			}
			all, err = c.PickerLaunchersOn(callCtx, mid, "")
			if err == nil {
				list, err = c.inboxLaunchersOf(ctx, mid, all)
				if err == nil {
					unavailable = c.purposeUnavailable(ctx, mid, PurposeAgent, all, list, c.host.RequestLang(r))
				}
			}
		default:
			callCtx := ctx
			if refresh {
				callCtx = WithLauncherRefresh(ctx)
			}
			list, err = c.PickerLaunchersOn(callCtx, mid, host)
			list = slices.DeleteFunc(list, func(l assistantwire.ConfiguredLauncher) bool {
				return proto.IsExternalLauncher(l.Name) || l.Source == proto.ExternalLauncherSource
			})
		}
		if err != nil {
			if (!d.Online || !IsLauncherQueryTimeout(err)) && IsLauncherQueryReconnecting(err) {
				apierr.Call(w, ReconnectingLauncherErrorOn(textfmt.FirstNonEmpty(d.Name, mid), err))
				return
			}
			apierr.Call(w, err)
			return
		}
		if purpose == PurposeSupervise {
			list, unavailable = supervisionPickerLaunchers(list, unavailable, c.host.RequestLang(r))
		}
		// A launcher whose latest check failed is left out of the pickers and of the presets that name it; the launcher
		// the configuration runs with no pick stays, with its record, so the form can still say why this start may fail.
		// New Agent lists the ones left out as unavailable, with why (#14535).
		def := c.PickerDefault(ctx, r, all)
		if (purpose == "" || purpose == "agent.new") && host == "" {
			def = c.DesktopDefaultHere(ctx, d, def, list) // no Claude desktop app here: what the start runs instead
		}
		keep, _ := def["provider"].(string)
		healthKeep := keep
		if purpose == "assistant" {
			healthKeep = "" // Assistant keeps failed defaults visible in unavailable, never as pickable launchers.
		}
		shown, left := c.WithHealthForPurpose(ctx, d, purpose, list, healthKeep, refresh)
		if (purpose == "" || purpose == "agent.new") && host == "" {
			// a default a sign-in check found signed out here is left out above: what a start that keeps the default
			// runs instead (#24277), the person seeing it before they start
			def = c.SignedInDefaultHere(ctx, d, def, shown)
		}
		// A Persona-managed provider shows its display name over its ID (launcher_auto_name), and a runtime's provider the
		// name the runtime gives it (Paseo's label, the node's display_name, #8261); tiers and default still name the
		// ID, which clients look up here.
		stored := c.StoredLaunchers(ctx)
		shownName := func(l assistantwire.ConfiguredLauncher) string {
			if proto.IsExternalLauncher(l.Name) && l.External != nil {
				return l.External.Name
			}
			j := slices.IndexFunc(stored, func(m StoredLauncher) bool { return m.Name == l.Name })
			if j >= 0 && proto.CanonicalLauncherSource(l.Source) == "persona" {
				if stored[j].ChannelAlias != "" {
					return ChannelAliasTitle(stored[j])
				}
				return stored[j].DisplayName
			}
			return l.DisplayName
		}
		machineKeys := c.machineKeysOnce(ctx)
		for i, l := range shown {
			shown[i].DisplayName = shownName(l.ConfiguredLauncher)
			shown[i].QuotaRoute = c.launcherQuotaRoute(ctx, d.ID, l.Launcher, machineKeys)
		}
		for i, l := range left {
			left[i].DisplayName = shownName(l.ConfiguredLauncher)
			left[i].QuotaRoute = c.launcherQuotaRoute(ctx, d.ID, l.Launcher, machineKeys)
		}
		if purpose == "" || purpose == "agent.new" {
			c.populateDefaultPermissionModes(ctx, mid, d.Reachable, shown, stored)
		}
		out := map[string]any{"launchers": shown, "default": def}
		if purpose == "assistant" {
			// Match the separate assistant.main request, which resolves the default without a picker list.
			out["main_default"] = c.assistantPickerDefaultFor(ctx, mid, nil, PurposeMain)
		}
		if unavailable != nil {
			out["unavailable"] = unavailable
		}
		if purpose == "" || purpose == "agent.new" || purpose == PurposeAgent {
			if purpose == "" || purpose == "agent.new" {
				// where a start that keeps the default opens, when the computer starts New Agents as Orca chats (#17650)
				if opens := c.orcaChatDefault(ctx, d, def, r.URL.Query().Get("host")); opens != nil {
					out["default_opens"] = opens
				}
			}
			usable := make([]assistantwire.ConfiguredLauncher, 0, len(shown))
			for _, l := range shown {
				usable = append(usable, l.ConfiguredLauncher)
			}
			if p, tiers := c.pickerTiersForPurpose(ctx, mid, usable, purpose); len(tiers) > 0 {
				out["tiers"], out["tiers_profile"] = tiers, map[string]string{"id": p.ID, "name": p.Name}
			}
		}
		if purpose == "" || purpose == "agent.new" || purpose == "assistant" || purpose == "task" || purpose == PurposeSupervise || purpose == PurposeAgent {
			// The launchers whose latest check failed, and the providers left out here for their
			// own-service rule (#8109), as the main chat's has them: listed off, with why
			lang := c.host.RequestLang(r)
			skipped := slices.Clone(unavailable)
			skipped = append(skipped, UnhealthyUnavailable(lang, textfmt.FirstNonEmpty(d.Name, mid), left)...)
			if purpose == "" || purpose == "agent.new" {
				skipped = append(skipped, c.ownServiceSkipped(ctx, mid, list, lang)...)
			}
			if len(skipped) > 0 {
				out["unavailable"] = skipped
			}
		}
		apierr.WriteJSON(w, out)
	})
	c.host.Handle("GET /api/v1/machines/{mid}/launchers/{name}/models", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(WithLauncherPurpose(r.Context(), r.URL.Query().Get("purpose")), 70*time.Second)
		defer cancel()
		refresh := r.URL.Query().Get("refresh") == "1"
		if refresh {
			ctx, _ = devicelist.LiveContext(ctx)
		} else {
			ctx = devicelist.WithCachedDevices(ctx)
		}
		ctx = c.host.WithRequestDeviceMemo(ctx)
		mid := r.PathValue("mid")
		d, ok := c.host.Device(ctx, mid)
		if !ok {
			apierr.Write(w, http.StatusNotFound, ErrUnknownMachine)
			return
		}
		if host := r.URL.Query().Get("host"); launcherPurpose(ctx) == "" && (host == "agy" || proto.IsEngineHost(host)) {
			ctx = context.WithValue(ctx, LauncherModelHostKey{}, host)
		}
		name := r.PathValue("name")
		res, err := c.AskLauncherModels(ctx, mid, name, refresh)
		if err != nil {
			writeLauncherModelsErrFor(w, textfmt.FirstNonEmpty(d.Name, mid), name, err)
			return
		}
		models := c.WithCustomModels(ctx, mid, name, res)
		limits, pending := c.LauncherModelQuotaView(ctx, mid, name, models)
		apierr.WriteJSON(w, struct {
			proto.LauncherModels
			UnavailableModels  map[string]*time.Time `json:"unavailable_models,omitempty"`
			PendingQuotaModels []string              `json:"pending_quota_models,omitempty"`
		}{models, limits, pending})
	})
	c.customModelRoutes()
	c.host.Handle("GET /api/v1/launchers/presets", func(w http.ResponseWriter, r *http.Request) {
		apierr.WriteJSON(w, map[string]any{"presets": c.launcherPresets(r.Context())})
	})
}

// pickMachine is the machine to ask about a launcher the machines in has have: want when it has it, else the
// assistant's, the hub's own, then the others; the first of them online. false when none is.
func (c *Component) pickMachine(ctx context.Context, has []string, want string) (string, bool) {
	devices := c.host.DeviceList(ctx)
	local := ""
	for _, d := range devices {
		if d.Kind == "local" {
			local = d.ID
			break
		}
	}
	order := append([]string{want, c.host.Settings(ctx).machineID, local}, has...)
	for _, id := range order {
		if id == "" || !slices.Contains(has, id) {
			continue
		}
		if slices.ContainsFunc(devices, func(d assistantwire.Device) bool { return d.ID == id && d.Online }) {
			return id, true
		}
	}
	return "", false
}

func assistantPickerFullRequest(r *http.Request) bool {
	return slices.Equal(r.Header.Values(assistantwire.RoleHeader), []string{"full"}) && len(r.Header.Values(assistantwire.ExtensionHeader)) == 0
}

// assistantRuntimePickerProviders supplies runtime launchers missing from Model Providers but pickable in Assistant.
// It uses the native picker's capability and health rules, never an external inventory or a different computer.
func (c *Component) assistantRuntimePickerProviders(ctx context.Context, machine string, catalog []ModelProvider) []ModelProvider {
	sources, err := c.runtimeModelSources(ctx, machine)
	if err != nil {
		return nil
	}
	var out []ModelProvider
	for _, l := range sources {
		if !l.Assistant {
			continue
		}
		id := LauncherProvider(l.Name)
		if slices.ContainsFunc(catalog, func(v ModelProvider) bool {
			return v.ID == id && (!RuntimeSource(v.Source) || v.Source != l.Source || v.Agent != cmp.Or(l.AgentType, l.Agent))
		}) ||
			slices.ContainsFunc(out, func(v ModelProvider) bool { return v.ID == id }) {
			continue
		}
		out = append(out, l.provider(machine))
	}
	return out
}

// providerModels serves the model list for a launcher. Catalog providers can use any online machine that offers them
// (pickMachine); a runtime choice can only be resolved on its exact machine with full credentials.
func (c *Component) providerModels(w http.ResponseWriter, r *http.Request) {
	extension := r.Header.Get(assistantwire.RoleHeader) == roleExtension
	ctx, cancel := context.WithTimeout(r.Context(), 70*time.Second)
	defer cancel()
	// pickMachine chooses the node to query from a live inventory. WithRequestDeviceMemo also enables WithSettingsMemo.
	ctx = c.host.WithRequestDeviceMemo(ctx)
	name, ok := strings.CutPrefix(r.PathValue("id"), "launcher.")
	if !ok || name == "" {
		apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-models_launchers.err_no_models"))
		return
	}
	found, everywhere := name == "claude", name == "claude"
	ordinary := found
	var has []string
	for _, v := range c.LauncherViewsFrom(ctx, c.ZshrcLaunchers(ctx, false), c.StoredLaunchers(ctx)) {
		if v.Name != name {
			continue
		}
		if v.Kind == "api" {
			apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-models_launchers.err_api_no_models"))
			return
		}
		found = true
		ordinary = ordinary || !RuntimeSource(v.Source)
		if compat.Source(v.Source) == "persona" { // personad launch runs on every computer in the provider's scope
			if l, ok := c.ManagedNamed(ctx, name); ok {
				for _, d := range c.host.DeviceList(ctx) {
					if c.ScopeReason(l, d.ID) == "" {
						has = append(has, d.ID)
					}
				}
				continue
			}
		}
		everywhere = everywhere || len(v.Machines) == 0
		has = append(has, v.Machines...)
	}
	if !found && name == ClaudeDesktopLauncher {
		// Claude's desktop app is Agents' provider, not a listed one (models_desktop.go): the computers that have it.
		p, ok := c.claudeDesktopProvider(ctx, c.ZshrcLaunchers(ctx, false), nil)
		found, has = ok, p.Machines
	}
	wantMachine := r.URL.Query().Get("machine")
	purpose := r.URL.Query().Get("purpose")
	var machine string
	runtimeLookup := !ordinary && name != ClaudeDesktopLauncher && assistantPickerFullRequest(r) && wantMachine != "" &&
		(purpose == "agent.new" || purpose == "assistant" || purpose == PurposeMain)
	if !found || runtimeLookup {
		if !assistantPickerFullRequest(r) || proto.IsExternalLauncher(name) {
			apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-models_launchers.err_no_provider"))
			return
		}
		switch purpose {
		case "", "assistant", PurposeMain:
			if wantMachine != "" && wantMachine == c.host.Settings(ctx).machineID &&
				slices.ContainsFunc(c.assistantRuntimePickerProviders(ctx, wantMachine, nil), func(v ModelProvider) bool { return v.ID == r.PathValue("id") }) {
				machine = wantMachine
				ctx = WithLauncherPurpose(ctx, "assistant")
			}
		case "agent.new":
			if wantMachine != "" {
				if v := c.agentNewRuntimeProvider(ctx, r.PathValue("id")); v != nil && c.runtimeAgentModelMachine(ctx, *v) == wantMachine {
					if d, ok := c.host.Device(ctx, wantMachine); ok {
						machine = wantMachine
						ctx = context.WithValue(ctx, LauncherModelHostKey{}, AgentStartHost(d, ""))
					}
				}
			}
		}
		if machine == "" {
			apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-models_launchers.err_no_provider"))
			return
		}
	} else {
		if everywhere {
			has = has[:0]
			for _, d := range c.host.DeviceList(ctx) {
				has = append(has, d.ID)
			}
		}
		if extension {
			wantMachine = "" // The extension gets the default online reader, never a machine of its choosing.
		}
		machine, ok = c.pickMachine(ctx, has, wantMachine)
		if !ok {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("assistant-models_launchers.err_all_offline"))
			return
		}
	}
	refresh := r.URL.Query().Get("refresh") == "1"
	var res proto.LauncherModels
	var err error
	if !found {
		// A runtime supplies this catalog itself. Don't augment it with a provider's inferred aliases or presets.
		res, err = c.LauncherModelRows(ctx, machine, name, refresh)
	} else {
		res, err = c.AskLauncherModels(ctx, machine, name, refresh)
	}
	if err != nil {
		if extension {
			writeExtensionModelCatalogError(w, http.StatusBadGateway)
			return
		}
		machineName := machine
		if d, ok := c.host.Device(ctx, machine); ok {
			machineName = textfmt.FirstNonEmpty(d.Name, machine)
		}
		writeLauncherModelsErrFor(w, machineName, name, err)
		return
	}
	if extension {
		apierr.WriteJSON(w, providerModelsForExtension(res))
		return
	}
	apierr.WriteJSON(w, struct {
		proto.LauncherModels
		Machine string `json:"machine"`
	}{c.WithCustomModels(ctx, machine, name, res), machine})
}

// writeLauncherModelsErr answers a failed /model list: a node too old to list them is 404 like an older hub (the apps
// leave the picker out instead of offering a retry that cannot work).
func writeLauncherModelsErr(w http.ResponseWriter, err error) {
	writeLauncherModelsErrFor(w, "", "", err)
}

func writeLauncherModelsErrFor(w http.ResponseWriter, machineName, launcher string, err error) {
	if strings.HasPrefix(err.Error(), "unknown method") {
		apierr.WriteCode(w, http.StatusNotFound, proto.CodeNodeOutdated, i18n.Err("assistant-models_launchers.err_node_outdated"))
		return
	}
	var re *rpc.Error
	if errors.As(err, &re) && (re.Code == "internal" || re.Code == "") {
		if msg := launcherModelHint(i18n.OfWriter(w), re.Message); msg != "" {
			body := apierr.CallStatusBody(w, http.StatusBadGateway, err)
			body["user_message"] = msg
			apierr.WriteBody(w, http.StatusBadGateway, body)
			return
		}
		if launcherModelClaudeMissing(re.Message) {
			fields := map[string]string{"delivered": "none"}
			if launcher != "" {
				fields["launcher"] = launcher
			}
			data, _ := json.Marshal(fields)
			err = &rpc.Error{Code: proto.CodeClaudeMissing, Message: re.Message, Data: data}
		}
	}
	if IsLauncherQueryReconnecting(err) {
		apierr.Call(w, ReconnectingLauncherErrorOn(machineName, err))
		return
	}
	if machineName != "" {
		err = apierr.OnMachine(err, machineName)
	}
	apierr.Call(w, err)
}

// launcherModelClaudeMissing recognizes uncoded claude-not-found messages returned by older nodes during
// launchers.models discovery (e.g. `claude 没有给出模型列表：unexpected EOF（zsh:1: command not found: claude）` or
// `personad launch: claude not found in PATH ...`), so the hub maps them to structured claude_missing instead of 502.
func launcherModelClaudeMissing(message string) bool {
	if strings.Contains(message, "claude not found in PATH") {
		return true
	}
	for _, needle := range []string{
		"command not found: claude",
		": claude: command not found",
		"claude: command not found",
		"Unknown command: claude",
		"Unknown command 'claude'",
		": claude: not found",
	} {
		if strings.Contains(message, needle) {
			return true
		}
	}
	return false
}

// Older companions report these failures as text. Keep arbitrary CLI output out of the picker.
func launcherModelHint(lang i18n.Lang, message string) string {
	switch message {
	case "agy uses a Gemini API key provider but GEMINI_API_KEY is not set for the Persona companion",
		"GEMINI_API_KEY is not set. Set it on the managed agy launcher or companion.":
		return i18n.T(lang, "assistant-models_launchers.err_gemini_key")
	}
	if status, ok := strings.CutPrefix(message, "Gemini provider model list answered HTTP "); ok {
		if code, err := strconv.Atoi(status); err == nil && code >= 400 && code <= 599 && len(status) == 3 {
			return i18n.T(lang, "assistant-models_launchers.err_gemini_http", i18n.Args{"status": status})
		}
	}
	return ""
}

const claudeSettingsReadTimeout = 2 * time.Second

func isClaudePickerLauncher(l assistantwire.ConfiguredLauncher) bool {
	if proto.IsExternalLauncher(l.Name) || l.Source == proto.ExternalLauncherSource || l.Source == "claude_desktop" || l.Source == proto.SourceCodexApp {
		return false
	}
	agent := cmp.Or(l.AgentType, l.Agent)
	return agent == "" || agent == "claude"
}

func launcherArgsPermissionMode(args []string) string {
	mode := ""
	skip := false
	for i, a := range args {
		switch {
		case a == "--":
			if mode != "" {
				return mode
			}
			if skip {
				return proto.ModeBypass
			}
			return ""
		case a == "--dangerously-skip-permissions":
			skip = true
		case strings.HasPrefix(a, "--permission-mode="):
			mode = strings.TrimPrefix(a, "--permission-mode=")
		case a == "--permission-mode" && i+1 < len(args):
			mode = args[i+1]
		}
	}
	if mode != "" {
		return mode
	}
	if skip {
		return proto.ModeBypass
	}
	return ""
}

// claudeDefaultModeOn reads permissions.defaultMode from machine's Claude Code settings; returns "" on error or unset.
func (c *Component) claudeDefaultModeOn(ctx context.Context, mid string) string {
	readCtx, cancel := context.WithTimeout(ctx, claudeSettingsReadTimeout)
	defer cancel()
	var res struct {
		Settings []struct {
			Key   string `json:"key"`
			Value any    `json:"value"`
		} `json:"settings"`
	}
	if err := c.host.Call(readCtx, mid, assistantwire.DeviceClaudeSettings, map[string]any{}, &res); err != nil {
		return ""
	}
	for _, s := range res.Settings {
		if mode, _ := s.Value.(string); s.Key == proto.ClaudeDefaultModeSetting && slices.Contains(proto.PermissionModes, mode) {
			return mode
		}
	}
	return ""
}

// populateDefaultPermissionModes fills DefaultPermissionMode on each launcher so the New Agent dialog shows the mode
// that "Launcher default" actually runs in. Matches the node's claudeGatewayDefaultMode fallback for Claude gateways
// without a configured auto-mode classifier server.
func (c *Component) populateDefaultPermissionModes(ctx context.Context, mid string, reachable bool, shown []LauncherWithHealth, stored []StoredLauncher) {
	hasClaude := slices.ContainsFunc(shown, func(l LauncherWithHealth) bool {
		return isClaudePickerLauncher(l.ConfiguredLauncher)
	})
	machineClaudeDefault := ""
	if hasClaude && reachable {
		machineClaudeDefault = c.claudeDefaultModeOn(ctx, mid)
	}
	for i := range shown {
		l := shown[i].ConfiguredLauncher
		if isClaudePickerLauncher(l) {
			var explicitArgMode string
			var gateway bool
			var hasAutoServer bool
			if proto.CanonicalLauncherSource(l.Source) == "persona" {
				if j := slices.IndexFunc(stored, func(m StoredLauncher) bool { return m.Name == l.Name }); j >= 0 {
					m := stored[j]
					explicitArgMode = launcherArgsPermissionMode(m.Args)
					gateway = !proto.AnthropicAPI(c.effectiveBaseURL(m))
					if m.EnvSealed != "" {
						if env, err := c.OpenKey(m.EnvSealed); err == nil {
							if v, ok := EnvValue(env, "CLAUDE_CODE_AUTO_MODE_SERVER"); ok && strings.TrimSpace(v) != "" {
								hasAutoServer = true
							}
						}
					}
				}
			} else if strings.TrimSpace(l.BaseURL) != "" {
				gateway = !proto.AnthropicAPI(l.BaseURL)
			}
			switch {
			case explicitArgMode != "" && slices.Contains(proto.PermissionModes, explicitArgMode):
				shown[i].DefaultPermissionMode = explicitArgMode
			case gateway && !hasAutoServer:
				if machineClaudeDefault != "" && machineClaudeDefault != "auto" {
					shown[i].DefaultPermissionMode = machineClaudeDefault
				} else {
					shown[i].DefaultPermissionMode = proto.ModeDefault
				}
			case machineClaudeDefault != "":
				shown[i].DefaultPermissionMode = machineClaudeDefault
			}
			continue
		}
		if modes := l.PermissionModes.List(); len(modes) == 1 {
			shown[i].DefaultPermissionMode = modes[0]
			continue
		}
		agent := cmp.Or(l.AgentType, l.Agent)
		switch agent {
		case "agy":
			shown[i].DefaultPermissionMode = proto.ModeBypass
		case "cursor":
			shown[i].DefaultPermissionMode = c.CursorDefaultPermissionMode(ctx)
		case "codex", "traex":
			shown[i].DefaultPermissionMode = proto.ModeDefault
		}
	}
}
