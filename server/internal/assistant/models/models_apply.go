package models

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models/fallback"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ---- what a node call runs on ----

// ApplyModel fills params (a node call's: session.start, assistant.send…) with what purpose id runs on; a launcher,
// model, effort or permission_mode already in params is this call's own pick.
func (c *Component) ApplyModel(ctx context.Context, id string, params map[string]any) error {
	return c.ApplyModelBinding(ctx, id, params, false)
}

func hasExplicitOrchestrator(params map[string]any) bool {
	raw, ok := params["orchestrator"]
	if !ok || raw == nil {
		return false
	}
	if cfg, err := ParseOrchestratorParam(raw); err == nil {
		return cfg != nil && !cfg.Empty()
	}
	return true
}

func unpickedModelParams(params map[string]any) bool {
	return paramString(params, "launcher") == "" &&
		paramString(params, "model") == "" &&
		!hasExplicitOrchestrator(params)
}

func (c *Component) ApplyModelBinding(ctx context.Context, id string, params map[string]any, launcherDefaultModel bool) error {
	p, err := c.ModelPurposeDef(ctx, id)
	if err != nil {
		return err
	}
	if targetMachine := cmp.Or(paramString(params, "machine_id"), poolMachine(ctx)); targetMachine != "" {
		p.MachineID = targetMachine
	}
	unpicked := unpickedModelParams(params)
	b, speed, sel, err := c.purposeBinding(ctx, id, p, unpicked, true, "")
	if err != nil {
		return err
	}
	if err := c.applyBinding(ctx, id, p, params, b, speed, launcherDefaultModel); err != nil {
		if sel.probeToken != 0 {
			c.purposeHealth.ReleaseProbe(sel.probeKey, sel.probeToken)
		}
		return err
	}
	if id == PurposeAgent {
		attemptLauncher := paramString(params, "launcher")
		attemptModel := paramString(params, "model")
		if unpicked && attemptLauncher != "" && strings.TrimSpace(b.Provider) == LauncherProvider(attemptLauncher) && strings.TrimSpace(b.Model) != "" {
			attemptModel = strings.TrimSpace(b.Model)
		}
		c.recordInboxStartAttempt(ctx, attemptLauncher, attemptModel, sel.probeKey, sel.probeToken)
	}
	return nil
}

// Default is what a call that picks no launcher runs on under one purpose (purposeBinding: its binding, its execution
// pool's candidate, a configured launcher backup chain candidate, or a role fallback), resolved once, when first asked,
// and kept: what DefaultLeavesProfile or a relay checks is what Apply puts on the call, even when the pool's candidate
// or a health result changes in between. One serves one call, from one goroutine.
type Default struct {
	c        *Component
	id       string
	resolved bool
	purpose  ModelPurpose
	binding  assistantwire.ModelBinding
	speed    string
	sel      launcherBackupSelection
	err      error
}

// DefaultOf is purpose id's Default, not resolved yet.
func (c *Component) DefaultOf(id string) *Default {
	return &Default{c: c, id: id}
}

// ReleaseProbe releases any half-open recovery probe acquired by this Default when the caller
// cancels or abandons the launch before reaching the upstream model service.
func (d *Default) ReleaseProbe() {
	if d == nil || d.c == nil || d.sel.probeToken == 0 {
		return
	}
	tok := d.sel.probeToken
	d.sel.probeToken = 0
	d.c.purposeHealth.ReleaseProbe(d.sel.probeKey, tok)
}

// resolve is d's binding, resolved on the first call without claiming a half-open probe lease.
// Half-open probe acquisition and route telemetry occur when Apply commits the launch.
func (d *Default) resolve(ctx context.Context) (assistantwire.ModelBinding, error) {
	if !d.resolved {
		d.resolved = true
		if d.purpose, d.err = d.c.ModelPurposeDef(ctx, d.id); d.err == nil {
			if m := poolMachine(ctx); m != "" {
				d.purpose.MachineID = m
			}
			d.binding, d.speed, d.sel, d.err = d.c.purposeBinding(ctx, d.id, d.purpose, true, false, "")
		}
	}
	return d.binding, d.err
}

// Apply is ApplyModel on the binding d resolved, for a call that picks no launcher, model, or
// orchestrator; one that names any of those is ApplyModel's.
func (d *Default) Apply(ctx context.Context, params map[string]any) error {
	if !unpickedModelParams(params) {
		d.ReleaseProbe()
		return d.c.ApplyModel(ctx, d.id, params)
	}
	if !d.resolved {
		d.resolved = true
		if d.purpose, d.err = d.c.ModelPurposeDef(ctx, d.id); d.err == nil {
			if targetMachine := cmp.Or(paramString(params, "machine_id"), poolMachine(ctx)); targetMachine != "" {
				d.purpose.MachineID = targetMachine
			}
			d.binding, d.speed, d.sel, d.err = d.c.purposeBinding(ctx, d.id, d.purpose, true, true, "")
		}
		if d.err != nil {
			return d.err
		}
	} else {
		if d.err != nil {
			return d.err
		}
		if d.purpose.MachineID == "" {
			if targetMachine := cmp.Or(paramString(params, "machine_id"), poolMachine(ctx)); targetMachine != "" {
				d.purpose.MachineID = targetMachine
			}
		}
		if d.sel.probeDue && d.sel.probeToken == 0 {
			// A prior resolve() already committed d.binding.Provider to pre-flight checks
			// (DefaultLeavesProfile, inboxSessionIncompatibleInPlace, relayDefaultModel).
			// Atomically claim the single half-open probe now, allowing fallback only within
			// the same provider so Apply never silently drifts across engine/profile boundaries.
			b, speed, sel, err := d.c.purposeBinding(ctx, d.id, d.purpose, true, true, d.binding.Provider)
			if err != nil {
				return err
			}
			if b.Provider == d.binding.Provider {
				d.binding, d.speed, d.sel = b, speed, sel
			} else if sel.probeToken != 0 {
				d.c.purposeHealth.ReleaseProbe(sel.probeKey, sel.probeToken)
			}
		} else if d.sel.primaryKey.Provider != "" && !d.sel.committed {
			d.sel.committed = true
			if d.sel.fallbackLabel != "" {
				d.c.purposeHealth.NoteFallbackRouted(d.sel.primaryKey, d.sel.fallbackLabel, d.c.hostLogf())
			} else {
				d.c.purposeHealth.clearActiveFallback(d.sel.primaryKey)
			}
		}
	}
	if err := d.c.applyBinding(ctx, d.id, d.purpose, params, d.binding, d.speed, false); err != nil {
		d.ReleaseProbe()
		return err
	}
	return nil
}

// applyBinding is ApplyModelBinding once purpose id (defined as p) resolved to b, at speed.
func (c *Component) applyBinding(ctx context.Context, id string, p ModelPurpose, params map[string]any, b assistantwire.ModelBinding, speed string, launcherDefaultModel bool) error {
	launcher, _ := params["launcher"].(string)
	params["launch"] = p.LaunchForm() // a caller cannot override the purpose's execution form
	// The runtime acknowledges the native tier before the first turn. Existing
	// chats retain the speed their thread has already accepted.
	if _, set := params["service_tier"]; !set && params["session_id"] == nil && proto.FasterSpeed(speed) {
		name, _ := strings.CutPrefix(b.Provider, "launcher.")
		if c.LauncherAgent(ctx, p.MachineID, name) == "codex" {
			params["service_tier"] = proto.CodexServiceTier(speed)
		}
	}
	if launcher != "" && LauncherProvider(launcher) != b.Provider {
		b = assistantwire.ModelBinding{Provider: LauncherProvider(launcher)}
	}
	if b.Model != "" && strings.HasPrefix(b.Provider, "launcher.") && !proto.ValidModelID(b.Model) {
		// Configured before a launcher's model was held to the model id rule (#1644; Model configuration refuses it as
		// an edit now): the launcher's own default, rather than every run of this purpose failing, the main chat's too.
		c.host.Logf("model config %s: %q is no model id, running %s's default", id, textfmt.Clip(b.Model, 80), b.Provider)
		b.Model = ""
	}
	defaultModel := strings.TrimSpace(b.Model)
	modelOverridden := false
	if model, _ := params["model"].(string); strings.TrimSpace(model) != "" {
		nextModel := strings.TrimSpace(model)
		modelOverridden = !strings.EqualFold(nextModel, defaultModel)
		b.Model = nextModel // this call's pick: finishModel refuses one that is no model id
		if !proto.IsOrchestratorModelID(b.Model) {
			b.Orchestrator = proto.OrchestratorConfig{}
		}
	} else {
		delete(params, "model")
		if launcherDefaultModel {
			b.Model = "" // the parent explicitly ran without a model override
		}
	}
	if id != "agent.new" {
		if rt, _ := params["runtime"].(string); rt == "agentsdk" || rt == "cli" {
			delete(params, "runtime")
		}
	}
	if rawOrch, hasOrch := params["orchestrator"]; hasOrch {
		orch, err := ParseOrchestratorParam(rawOrch)
		if err != nil {
			return err
		}
		if orch != nil {
			b.Orchestrator = orch.Value()
		} else {
			b.Orchestrator = proto.OrchestratorConfig{}
		}
	}
	if effort, _ := params["effort"].(string); strings.TrimSpace(effort) != "" {
		b.Effort = strings.TrimSpace(effort)
	} else if native, _ := params["launcher_default_effort"].(bool); id == "agent.new" && native && launcher != "" {
		b.Effort = ""
	} else if modelOverridden {
		// An explicit model override different from the purpose's configured model must not inherit that
		// configured default's thinking effort (e.g. default agy gemini-4-neon-xhigh + xhigh overriding
		// an explicit gemini-4-neon-low start back to xhigh).
		b.Effort = ""
		delete(params, "effort")
	}
	if mode, _ := params["permission_mode"].(string); strings.TrimSpace(mode) != "" {
		b.PermissionMode = strings.TrimSpace(mode)
	}
	return c.FinishModel(ctx, id, params, b)
}

// purposeBinding is what purpose id (defined as p) runs on: its binding, and for a call that picks no launcher,
// model, or orchestrator (unpicked) the candidate its execution pool, configured launcher backup chain, or role
// fallbacks (the background supervisor's) choose instead, with the speed of a role's pick and backup selection state.
// When pinProvider is non-empty, launcher backup failover only considers candidates sharing pinProvider.
func (c *Component) purposeBinding(ctx context.Context, id string, p ModelPurpose, unpicked, claimProbe bool, pinProvider string) (b assistantwire.ModelBinding, speed string, sel launcherBackupSelection, err error) {
	var record *ModelRecord
	if id == PurposeSupervise || id == kb.PurposeMeetingRoom {
		read, err := c.ModelRecord(ctx, id)
		if err != nil {
			return b, "", sel, err
		}
		record = &read
	}
	var evalRecord ModelRecord
	if b, evalRecord, err = c.resolveModelRecord(ctx, id, record); err != nil || !unpicked {
		return b, "", sel, err
	}
	resolvedFallback := false
	if resolved, ok, rerr := c.resolveFallbackLauncherBinding(ctx, id, p.MachineID, b); rerr != nil {
		return b, "", sel, rerr
	} else if ok {
		b, resolvedFallback = resolved, true
	}
	if !resolvedFallback {
		if poolBinding, ok := c.purposePoolBinding(ctx, p); ok {
			b = poolBinding
		}
	}
	if p.Kind == "launcher" && !resolvedFallback {
		if backups := c.launcherFallbackChain(ctx, p, evalRecord); len(backups) > 0 {
			b, sel = c.selectLauncherBackupCandidate(ctx, p, b, backups, claimProbe, pinProvider)
		}
	}
	if record == nil || record.Role == nil {
		return b, "", sel, nil
	}
	speed = record.Role.Speed
	if len(record.Role.Fallbacks) > 0 {
		tier, err := c.supervisionTier(ctx, *record)
		if err != nil {
			if sel.probeToken != 0 {
				c.purposeHealth.ReleaseProbe(sel.probeKey, sel.probeToken)
			}
			return b, "", launcherBackupSelection{}, err
		}
		profile := &ModelProfile{Tiers: map[string]ModelTier{SuperviseRole: tier}}
		pick, err := c.PickTierCandidate(ctx, SuperviseRole, TierFacts{Machine: p.MachineID, Profile: profile})
		if err != nil {
			if sel.probeToken != 0 {
				c.purposeHealth.ReleaseProbe(sel.probeKey, sel.probeToken)
			}
			return b, "", launcherBackupSelection{}, err
		}
		if pick.Candidate > 0 {
			if sel.probeToken != 0 {
				c.purposeHealth.ReleaseProbe(sel.probeKey, sel.probeToken)
			}
			sel = launcherBackupSelection{}
			b, speed = bindingForTierCandidate(pick.Tier.First()), pick.Tier.Speed
		}
	}
	return b, speed, sel, nil
}

func ParseOrchestratorParam(raw any) (*proto.OrchestratorConfig, error) {
	if raw == nil {
		return nil, nil
	}
	switch v := raw.(type) {
	case *proto.OrchestratorConfig:
		if err := v.Validate(); err != nil {
			return nil, err
		}
		return v.Normalized(), nil
	case proto.OrchestratorConfig:
		if err := v.Validate(); err != nil {
			return nil, err
		}
		return v.Normalized(), nil
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		var cfg proto.OrchestratorConfig
		if err := json.Unmarshal(b, &cfg); err != nil {
			return nil, err
		}
		if err := cfg.Validate(); err != nil {
			return nil, err
		}
		return cfg.Normalized(), nil
	}
}

// WithNewConversationProfile puts the profile the main chat's settings start new conversations in (#4633) into a new
// conversation's params (assistant.send, assistant.warm): only when the start names none of its own, and only for
// Claude Code, the one agent with profiles. True when it did, so a node too old for config_dir can be asked again
// without it. Nothing else is told it: an existing conversation keeps the profile it was started in.
//
// The setting is read from the main chat whatever purpose the conversation starts under: only `assistant` stores it,
// and a purpose that inherits from Agents (an extension's lark.agent) would otherwise resolve without it and start in
// Persona's own, possibly signed-out profile (#10859). startOn leaves out guests and the Inbox AI twin.
func (c *Component) WithNewConversationProfile(ctx context.Context, machine string, params map[string]any) bool {
	if _, asked := params["config_dir"]; asked {
		return false
	}
	b, err := c.ResolveModel(ctx, "assistant")
	if err != nil || b.ConfigDir == "" {
		return false
	}
	if used, _ := params["launcher"].(string); used != "" && used != "claude" {
		// One hidden from the pickers still runs what it runs (withUnhidden, as startOn reads it).
		if agent := c.LauncherAgent(WithUnhidden(ctx, used), machine, used); agent != "" && agent != "claude" {
			return false
		}
	}
	params["config_dir"] = b.ConfigDir
	return true
}

// ApplyPickedModel is applyModel for a launcher/model picked for one send (the chat's menu): with no model the
// launcher's own default stays, instead of the purpose's configured one.
func (c *Component) ApplyPickedModel(ctx context.Context, params map[string]any) error {
	name, _ := params["launcher"].(string)
	if name == "" {
		return nil
	}
	b := assistantwire.ModelBinding{Provider: LauncherProvider(name)}
	if m, _ := params["model"].(string); strings.TrimSpace(m) != "" {
		b.Model = strings.TrimSpace(m)
	} else {
		delete(params, "model") // the launcher's own default
	}
	if e, _ := params["effort"].(string); e != "" {
		b.Effort = e
	}
	if rawOrch, hasOrch := params["orchestrator"]; hasOrch {
		orch, err := ParseOrchestratorParam(rawOrch)
		if err != nil {
			return err
		}
		if orch != nil {
			b.Orchestrator = orch.Value()
		}
	}
	if !ExternalProvider(b.Provider) {
		if rt, _ := params["runtime"].(string); rt == "agentsdk" || rt == "cli" {
			delete(params, "runtime")
		}
	}
	return c.FinishModel(ctx, "assistant", params, b)
}

// FinishModel puts a final binding into params: the launcher name, the model / effort set, the execution fingerprint.
// A launcher's model goes to the agent as --model, so it has to be a model id (#1644): a call's own pick that is not
// one is refused here (a configured one that is not was dropped by applyModel).
func (c *Component) FinishModel(ctx context.Context, id string, params map[string]any, b assistantwire.ModelBinding) error {
	delete(params, "external")
	name, ok := strings.CutPrefix(b.Provider, "launcher.")
	if !ok {
		if strings.HasPrefix(id, "plugin.") {
			params["model"] = b.Model
			return nil
		}
		return i18n.Err("assistant-models.err_not_launcher")
	}
	if ExternalProvider(b.Provider) {
		if err := c.applyExternalScope(ctx, id, params, b); err != nil {
			return err
		}
	}
	if resolved, ok, err := c.resolveFallbackLauncherBinding(ctx, id, cmp.Or(paramString(params, "machine_id"), c.host.Settings(ctx).machineID), b); err != nil {
		return err
	} else if ok {
		b = resolved
		name = strings.TrimPrefix(b.Provider, "launcher.")
	}
	if err := CheckModelID(b.Model); err != nil {
		return err
	}
	for _, provider := range c.StoredLaunchers(ctx) {
		if provider.Name == name && b.Model == "" {
			if model, unlisted := UnlistedGatewayModel(provider, ""); unlisted {
				return i18n.Err("assistant-model_profiles.err_tier_model_not_listed", i18n.Args{"launcher": provider.Name, "model": model})
			}
		}
		// A direct API provider speaking Messages starts Claude on its gateway (node, contract #2455 §2);
		// other direct API protocols cannot.
		if provider.Name == name && provider.Kind == "api" && !MessagesAPI(provider.API) {
			return i18n.Err("assistant-models.err_api_as_launcher")
		}
	}
	params["launcher"] = name
	if b.Model != "" {
		params["model"] = b.Model
	}
	if proto.IsOrchestratorModelID(b.Model) {
		b.Effort = ""
		delete(params, "effort")
	} else if b.Effort != "" {
		params["effort"] = b.Effort
	}
	if err := b.Orchestrator.Validate(); err != nil {
		return err
	}
	if !(&b.Orchestrator).Empty() {
		if b.Model != "" && !proto.IsOrchestratorModelID(b.Model) {
			return errors.New("orchestrator planner and executor settings require an Orchestrator model")
		}
		params["orchestrator"] = b.Orchestrator.Ptr()
	} else {
		delete(params, "orchestrator")
	}
	if b.PermissionMode != "" {
		params["permission_mode"] = b.PermissionMode
	}
	if _, done := params["exec"]; !done && !ExternalProvider(b.Provider) {
		c.WithBindingTurn(ctx, params, name, b.Model, b.Effort)
	}
	// Project only the outgoing pair. Keep the requested spec intact for
	// conversation picks, attribution and older clients. A missing machine id
	// still allows the cold-catalog suffix fold (normalize skips the node probe
	// without a machine), matching the pre-#32231 contract for direct sends.
	if b.Model != "" && !ExternalProvider(b.Provider) {
		machine, _ := params["machine_id"].(string)
		turn, hasTurn := params["exec"].(proto.ExecTurn)
		model, effort := c.normalizeAgyVariantOn(ctx, machine, name, turn.Spec.Runtime, b.Model, b.Effort)
		if model != b.Model || effort != b.Effort {
			b.Model, b.Effort = model, effort
			params["model"] = model
			if effort == "" {
				delete(params, "effort")
			} else {
				params["effort"] = effort
			}
			if hasTurn {
				turn.WireModel, turn.WireEffort = model, effort
				params["exec"] = turn
			}
		}
	}
	c.stampBindingFingerprints(ctx, params, b)
	return nil
}

func paramString(params map[string]any, key string) string {
	s, _ := params[key].(string)
	return strings.TrimSpace(s)
}

// resolveFallbackLauncherBinding resolves a kind: "fallback" provider binding for a launcher purpose to the first
// compatible, healthy concrete launcher on machine (preferring targets with available headroom).
func (c *Component) resolveFallbackLauncherBinding(ctx context.Context, purposeID, machine string, b assistantwire.ModelBinding) (assistantwire.ModelBinding, bool, error) {
	name, ok := strings.CutPrefix(strings.TrimSpace(b.Provider), "launcher.")
	if !ok || name == "" {
		return b, false, nil
	}
	stored := c.StoredLaunchers(ctx)
	if !slices.ContainsFunc(stored, func(l StoredLauncher) bool { return l.Name == name && l.Kind == proto.KindFallback }) {
		return b, false, nil
	}
	p, err := c.ModelPurposeDef(ctx, purposeID)
	if err != nil {
		p = ModelPurpose{ID: purposeID, Kind: "launcher", MachineID: machine}
	} else if machine != "" {
		p.MachineID = machine
	}
	machine = cmp.Or(machine, p.MachineID)
	var here []proto.Launcher
	hereKnown := false
	if machine != "" {
		here, hereKnown = c.LaunchersHere(ctx, machine)
	}
	var roomHere []assistantwire.ConfiguredLauncher
	if p.ID == kb.PurposeMeetingRoom && machine != "" {
		roomHere = c.roomLaunchers(ctx, machine, "", false)
	}
	var accounts []proto.UsageAccount
	if dev := c.host.DeviceLayer(); dev != nil {
		accounts = dev.UsageAccounts(ctx)
	}
	now := time.Now()
	providers := c.ModelProviders(ctx)
	chosen, ok := fallback.SelectLauncher(fallback.Expand(managedLaunchersOf(stored), name, "", ""), b, func(t proto.FallbackTarget) (bool, bool, bool) {
		ln, isL := strings.CutPrefix(t.Provider, "launcher.")
		if !isL || ln == "" || proto.IsExternalLauncher(ln) {
			return false, false, false
		}
		if _, unlisted := unlistedFallbackTarget(stored, t, b.Model); unlisted {
			return false, false, false
		}
		var managedEntry *StoredLauncher
		for i := range stored {
			if stored[i].Name == ln {
				managedEntry = &stored[i]
				break
			}
		}
		if managedEntry != nil && managedEntry.Kind == "api" && !MessagesAPI(managedEntry.API) {
			return false, false, false
		}
		sub, found := lookupFallbackSubProvider(t.Provider, providers, stored)
		if !found {
			return false, false, false
		}
		if p.ID == kb.PurposeMeetingRoom {
			rm, ok, isolated := onRoomMachine(sub, stored, roomHere)
			if !ok {
				return false, false, false
			}
			if isolated {
				rm.guestMachines = []string{cmp.Or(p.MachineID, "_")}
				rm.Agent = ""
			}
			sub = rm
		}
		if !c.ModelProviderCompatible(p, sub, stored) {
			return false, false, false
		}
		target := proto.Launcher{Name: ln}
		if managedEntry != nil && managedEntry.Kind == "api" && MessagesAPI(managedEntry.API) {
			if machine != "" && !c.UsableOn(ctx, *managedEntry, machine) {
				return false, false, false
			}
			target = proto.Launcher{Name: managedEntry.Name, BaseURL: managedEntry.BaseURL, Model: managedEntry.Model, Source: "persona"}
		} else if hereKnown {
			idx := slices.IndexFunc(here, func(l proto.Launcher) bool { return l.Name == ln })
			if idx < 0 {
				return false, false, false
			}
			target = here[idx]
			cfgL := assistantwire.ConfiguredLauncher{Launcher: target, AgentType: cmp.Or(sub.Agent, viewAgent(LauncherView{Name: target.Name, Agent: target.Agent}))}
			if !c.ModelLauncherCompatible(p, cfgL, stored) {
				return false, false, false
			}
		}
		healthy := true
		if machine != "" {
			if _, bad := c.LauncherUnusable(ctx, machine, ln); bad {
				healthy = false
			}
		}
		saturated := false
		if healthy && machine != "" && len(accounts) > 0 {
			h := c.candidateHeadroom(ctx, accounts, machine, target, cmp.Or(t.Model, b.Model), now, CandidatePolicyOrdered)
			saturated = h.Known && h.H <= 0
		}
		return true, healthy, saturated
	})
	if !ok {
		return b, true, i18n.Err("assistant-models_launchers.err_fallback_no_target", i18n.Args{"name": name})
	}
	return chosen, true, nil
}

func (c *Component) stampBindingFingerprints(ctx context.Context, params map[string]any, b assistantwire.ModelBinding) {
	// The profile and permission mode new conversations start in are not what a running process runs on (#4633): choosing one restarts nothing.
	b.ConfigDir = ""
	b.PermissionMode = ""
	raw, _ := json.Marshal(b)
	sum := sha256.Sum256(append([]byte(c.ModelBindingFingerprint(ctx, b)), raw...))
	params["model_fingerprint"] = hex.EncodeToString(sum[:])
	// proc_fingerprint is model_fingerprint as a process key (docs/assistant/execution-spec.md, "Switch levels"):
	// without the model and effort, which a node switches in the running process, and without the launcher's model
	// list. A node from before reads only model_fingerprint and restarts on them as it always did.
	b.Model, b.Effort, b.Orchestrator = "", "", proto.OrchestratorConfig{}
	raw, _ = json.Marshal(b)
	sum = sha256.Sum256(append([]byte(c.processBindingFingerprint(ctx, b)), raw...))
	params["proc_fingerprint"] = hex.EncodeToString(sum[:])
}
