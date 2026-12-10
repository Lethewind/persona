package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ---- what a node call runs on ----

// ApplyModel fills params (a node call's: session.start, assistant.send…) with what purpose id runs on; a launcher,
// model, effort or permission_mode already in params is this call's own pick.
func (c *Component) ApplyModel(ctx context.Context, id string, params map[string]any) error {
	return c.ApplyModelBinding(ctx, id, params, false)
}

func (c *Component) ApplyModelBinding(ctx context.Context, id string, params map[string]any, launcherDefaultModel bool) error {
	p, err := c.ModelPurposeDef(ctx, id)
	if err != nil {
		return err
	}
	var record *ModelRecord
	if id == PurposeSupervise {
		read, err := c.ModelRecord(ctx, id)
		if err != nil {
			return err
		}
		record = &read
	}
	b, err := c.ResolveModelRecord(ctx, id, record)
	if err != nil {
		return err
	}
	params["launch"] = p.LaunchForm() // a caller cannot override the purpose's execution form
	launcher, _ := params["launcher"].(string)
	if launcher == "" {
		if poolBinding, ok := c.purposePoolBinding(ctx, p); ok {
			b = poolBinding
		}
	}
	if record != nil && record.Role != nil && launcher == "" {
		speed := record.Role.Speed
		if len(record.Role.Fallbacks) > 0 {
			tier, err := c.supervisionTier(ctx, *record)
			if err != nil {
				return err
			}
			profile := &ModelProfile{Tiers: map[string]ModelTier{SuperviseRole: tier}}
			pick, err := c.PickTierCandidate(ctx, SuperviseRole, TierFacts{Machine: p.MachineID, Profile: profile})
			if err != nil {
				return err
			}
			if pick.Candidate > 0 {
				b = bindingForTierCandidate(pick.Tier.First())
				speed = pick.Tier.Speed
			}
		}
		// The runtime acknowledges the native tier before the first turn. Existing
		// chats retain the speed their thread has already accepted.
		if _, set := params["service_tier"]; !set && params["session_id"] == nil && proto.FasterSpeed(speed) {
			name, _ := strings.CutPrefix(b.Provider, "launcher.")
			if c.LauncherAgent(ctx, p.MachineID, name) == "codex" {
				params["service_tier"] = proto.CodexServiceTier(speed)
			}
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
	if err := CheckModelID(b.Model); err != nil {
		return err
	}
	if b.Model != "" && b.Effort != "" && !ExternalProvider(b.Provider) {
		runtime := ""
		if turn, ok := params["exec"].(proto.ExecTurn); ok {
			runtime = turn.Spec.Runtime
		}
		machine, _ := params["machine_id"].(string)
		nextModel, nextEffort := c.normalizeAgyVariantOn(ctx, machine, name, runtime, b.Model, b.Effort, false)
		if nextModel != b.Model {
			b.Model, b.Effort = nextModel, nextEffort
			if b.Effort == "" {
				delete(params, "effort")
			}
			if turn, ok := params["exec"].(proto.ExecTurn); ok {
				turn.WireModel = b.Model
				turn.WireEffort = b.Effort
				turn.Spec.Model = b.Model
				turn.Spec.Effort = b.Effort
				params["exec"] = turn
			}
		}
	}
	for _, provider := range c.StoredLaunchers(ctx) {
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
	c.stampBindingFingerprints(ctx, params, b)
	return nil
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
