package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Candidate models for model.complete (#10398, docs/extensions/extensions.md "Model calls"). A call may name models
// to try in order; one that fails, runs out of time, answers with nothing or does not match json_schema hands over
// to the next. The extension can request an effort for each model. The user chooses providers and can disable
// or replace the list in Settings › Model configuration (candidateSetting).

// Candidate modes of an extension's purpose.
const (
	candidatesExtension = "extension" // the lists the extension sends (the default)
	candidatesOff       = "off"       // ignore them: every call runs on the purpose's model
	CandidatesCustom    = "custom"    // the user's own list, for every call
)

// candidatesRequestedMost is how many of an extension's lists the hub remembers for the user to see.
const candidatesRequestedMost = 8

// candidatesRequestedRefresh is how stale a remembered list's last use may get before a call writes it again.
const candidatesRequestedRefresh = time.Hour

// modelCandidatePurpose reports whether p owns an editable direct-API candidate setting. Plan review deliberately
// remains a single concrete provider; shared purposes edit their owner record instead.
func modelCandidatePurpose(p ModelPurpose) bool {
	return p.Kind == "api" && p.ID != PurposeReviewPlan && p.recordOwner == ""
}

// CandidateSetting is what the user decided about a purpose's candidates, stored on its record.
type CandidateSetting struct {
	Mode   string                       `json:"mode"`
	Custom []assistantwire.ModelBinding `json:"custom,omitempty"` // provider and model (empty: the provider's default)
}

// modelCandidates is an extension purpose's candidates as Settings › Model configuration shows them.
type modelCandidates struct {
	Mode      string               `json:"mode"`
	Custom    []candidateRow       `json:"custom"`    // the user's list (mode custom)
	Requested []requestedChainView `json:"requested"` // the lists the extension sent lately, newest first
	Modes     []string             `json:"modes"`     // the modes the hub takes
	Most      int                  `json:"most"`      // how many candidates a list may have

	DirectProviderIDs []string `json:"direct_provider_ids"` // callable providers permitted for this purpose
}

// candidateRow is one candidate and where it would run now: Provider is empty and Available false when no provider
// the user configured offers it (or the user's pick cannot be called directly).
type candidateRow struct {
	Model        string `json:"model"`
	Provider     string `json:"provider,omitempty"`
	ProviderName string `json:"provider_name,omitempty"`
	Available    bool   `json:"available"`
	Problem      string `json:"problem,omitempty"`

	// Custom rows retain the exact setting. An empty setting uses the provider's current default model.
	ConfiguredModel *string `json:"configured_model,omitempty"`
}

// requestedChainView is one list the extension sent, with when it last did.
type requestedChainView struct {
	Models   []candidateRow `json:"models"`
	LastUsed time.Time      `json:"last_used"`
}

// requestedChain is how a list the extension sent is stored (model_candidates.requested.<id>).
type requestedChain struct {
	Models   []string  `json:"models"`
	LastUsed time.Time `json:"last_used"`
}

func requestedKey(purpose string) string { return "model_candidates.requested." + purpose }

// modelCandidate is one candidate of a call: what to call it, and the connection, or why there is none.
type modelCandidate struct {
	model           string // as the extension (or the user) named it
	provider        string // the provider's name, for the log line
	id              string // the provider's id (launcher.<name>)
	config          ai.Config
	requestedEffort assistantwire.ModelEffort // empty on legacy lists and user-selected chains
	problem         string                    // not "": it cannot be called
}

// candidateSettingOf is purpose's stored setting; nil for every purpose but an extension's, and for none stored.
func (c *Component) candidateSettingOf(ctx context.Context, purpose string) *CandidateSetting {
	if !isExtensionPurpose(purpose) {
		return nil
	}
	r, err := c.ModelRecord(ctx, purpose)
	if err != nil {
		c.host.Logf("assistant: candidates of %s: %v", purpose, err)
		return nil
	}
	return r.Candidates
}

// checkModelCandidates normalizes both request forms before provider lookup. A
// legacy empty list still selects the purpose's model.
func checkModelCandidates(p assistantwire.ModelCompleteParams) ([]assistantwire.ModelCandidate, error) {
	if p.Models != nil && p.Candidates != nil {
		return nil, invalidModelParams("models and candidates are mutually exclusive")
	}
	field, count := "models", len(p.Models)
	if p.Candidates != nil {
		field, count = "candidates", len(p.Candidates)
		if count == 0 {
			return nil, invalidModelParams("candidates must contain at least one entry")
		}
	}
	if count > assistantwire.ModelCandidatesMost {
		return nil, invalidModelParams("%s has at most %d entries", field, assistantwire.ModelCandidatesMost)
	}
	entries := p.Candidates
	if len(p.Models) > 0 {
		entries = make([]assistantwire.ModelCandidate, count)
		for i, model := range p.Models {
			entries[i].Model = model
		}
	}
	for i, entry := range entries {
		if !proto.ValidModelID(entry.Model) {
			return nil, invalidModelParams("%s[%d] is not a model id", field, i)
		}
		if slices.ContainsFunc(entries[:i], func(prev assistantwire.ModelCandidate) bool { return prev.Model == entry.Model }) {
			return nil, invalidModelParams("%s[%d] repeats %s", field, i, entry.Model)
		}
		if entry.Effort != "" && !entry.Effort.Valid() {
			return nil, invalidModelParams("candidates[%d].effort is invalid", i)
		}
	}
	return entries, nil
}

// modelCandidates applies the user's setting before resolving request entries.
// A nil chain runs the purpose's model.
func (c *Component) modelCandidates(ctx context.Context, purpose string, entries []assistantwire.ModelCandidate) []modelCandidate {
	setting := c.candidateSettingOf(ctx, purpose)
	mode := candidatesExtension
	if setting != nil && setting.Mode != "" {
		mode = setting.Mode
	}
	if len(entries) > 0 && isExtensionPurpose(purpose) {
		models := make([]string, len(entries))
		for i, entry := range entries {
			models[i] = entry.Model
		}
		c.noteRequested(ctx, purpose, models) // seen in Settings whatever the mode
	}
	switch mode {
	case candidatesOff:
		return nil
	case CandidatesCustom:
		chain := make([]modelCandidate, 0, len(setting.Custom))
		for _, b := range setting.Custom {
			chain = append(chain, c.pickedCandidate(ctx, b, ""))
		}
		return chain
	}
	if len(entries) == 0 {
		return nil
	}
	var own assistantwire.ModelBinding
	if b, err := c.ResolveModel(ctx, purpose); err == nil {
		own = b
	}
	chain := make([]modelCandidate, 0, len(entries))
	for _, m := range entries {
		chain = append(chain, c.offeredCandidate(ctx, own, m, ""))
	}
	return chain
}

// candidateProviders are the managed providers the hub can call directly, in the order a named model is looked
// for: first (the purpose's own provider) when it is one, then direct API providers, then keyed Messages launchers.
// Hidden ones and ones without an address or a key are left out.
func (c *Component) candidateProviders(ctx context.Context, first string) []StoredLauncher {
	hidden := c.HiddenLaunchers(ctx)
	var api, launchers []StoredLauncher
	var own *StoredLauncher
	for _, l := range c.StoredLaunchers(ctx) {
		if proto.IsExternalLauncher(l.Name) || slices.Contains(hidden, l.Name) || l.BaseURL == "" || l.KeySealed == "" {
			continue
		}
		if l.Kind != "api" && !MessagesAPI(l.API) {
			continue
		}
		if "launcher."+l.Name == first {
			own = &l
			continue
		}
		if l.Kind == "api" {
			api = append(api, l)
		} else {
			launchers = append(launchers, l)
		}
	}
	out := make([]StoredLauncher, 0, len(api)+len(launchers)+1)
	if own != nil {
		out = append(out, *own)
	}
	return append(append(out, api...), launchers...)
}

// providerOffers says whether l lists model: its default, a tier's, its small, subagent or custom model, or one of
// its model list.
func providerOffers(l StoredLauncher, model string) bool {
	for _, m := range []string{l.Model, l.SmallModel, l.SubagentModel, l.CustomModel, l.OpusModel, l.SonnetModel, l.HaikuModel, l.FableModel} {
		if m == model {
			return true
		}
	}
	if l.GatewayCatalog != nil {
		return slices.ContainsFunc(l.GatewayCatalog.Models, func(m proto.ProviderModel) bool { return m.ID == model }) ||
			slices.ContainsFunc(l.Models, func(m proto.ProviderModel) bool { return m.ID == model && m.Manual })
	}
	return slices.ContainsFunc(l.Models, func(m proto.ProviderModel) bool { return m.ID == model })
}

func providerLabel(l StoredLauncher) string { return cmp.Or(l.DisplayName, l.Name) }

// offeredCandidate finds model on the providers the user configured, own being the purpose's binding (#10657):
//  1. a provider that offers it: the purpose's own when it lists it or the purpose is bound to it there, then the
//     others that list it (candidateProviders' order);
//  2. else the purpose's own provider when it declares no models list: it has not said what it serves, so the
//     gateway is asked, and one that does not serve it fails like any candidate does.
//
// Any other provider without a list is not tried: an extension's model never lands on a connection the user did not
// choose for it.
func (s *Component) offeredCandidate(ctx context.Context, own assistantwire.ModelBinding, entry assistantwire.ModelCandidate, lang i18n.Lang) modelCandidate {
	model := entry.Model
	var problem string
	providers := s.candidateProviders(ctx, own.Provider)
	try := func(l StoredLauncher) (modelCandidate, bool) {
		config, err := s.ApiConfig(ctx, assistantwire.ModelBinding{Provider: "launcher." + l.Name, Model: model, Effort: string(entry.Effort)})
		if err != nil || config.RunLauncher != "" || !config.Configured() {
			if err != nil {
				problem = providerLabel(l) + ": " + i18n.Localize(err, lang.Or(s.host.Lang(ctx)))
			}
			return modelCandidate{}, false
		}
		if entry.Effort != "" && config.API == "responses" {
			// Responses uses the same effort vocabulary as Chat. Apply the
			// catalog to explicit choices without changing provider defaults.
			config.ReasoningEffort = ai.ChatEffortForModel(l.Models, config.Model, config.ReasoningEffort)
		}
		return modelCandidate{model: model, provider: providerLabel(l), id: "launcher." + l.Name, config: config, requestedEffort: entry.Effort}, true
	}
	isOwn := func(l StoredLauncher) bool { return own.Provider != "" && "launcher."+l.Name == own.Provider }
	for _, l := range providers {
		if providerOffers(l, model) || isOwn(l) && model == own.Model {
			if c, ok := try(l); ok {
				return c
			}
		}
	}
	for _, l := range providers {
		if isOwn(l) && len(l.Models) == 0 && l.GatewayCatalog == nil {
			if c, ok := try(l); ok {
				return c
			}
		}
	}
	if problem == "" {
		problem = Mc(lang.Or(i18n.En), "candidate_not_offered")
	}
	return modelCandidate{model: model, problem: problem}
}

// pickedCandidate is a candidate the user picked in Settings: their provider, and its default model when b has none.
func (c *Component) pickedCandidate(ctx context.Context, b assistantwire.ModelBinding, lang i18n.Lang) modelCandidate {
	name := strings.TrimPrefix(b.Provider, "launcher.")
	for _, l := range c.candidateProviders(ctx, "") {
		if l.Name != name {
			continue
		}
		config, err := c.ApiConfig(ctx, b)
		model := cmp.Or(b.Model, config.Model, l.Model)
		switch {
		case err != nil:
			return modelCandidate{model: model, id: b.Provider, problem: providerLabel(l) + ": " + i18n.Localize(err, lang.Or(c.host.Lang(ctx)))}
		case config.RunLauncher != "" || !config.Configured():
			return modelCandidate{model: model, id: b.Provider, problem: Mc(lang.Or(i18n.En), "candidate_not_direct", i18n.Args{"provider": providerLabel(l)})}
		}
		return modelCandidate{model: model, provider: providerLabel(l), id: "launcher." + l.Name, config: config}
	}
	return modelCandidate{model: cmp.Or(b.Model, name), id: b.Provider, problem: Mc(lang.Or(i18n.En), "candidate_provider_gone", i18n.Args{"provider": name})}
}

func (c *Component) hasRunnableCandidateAfter(purpose string, rest []modelCandidate, hasImages bool) bool {
	for _, next := range rest {
		if next.problem != "" || !next.config.Configured() || ai.Held(next.config) != nil {
			continue
		}
		if hasImages && (next.config.RunLauncher != "" || next.config.ModelNoImageInput) {
			continue
		}
		nextKey := PurposeHealthKey{Purpose: purpose, Provider: next.id, Model: cmp.Or(next.config.Model, next.model)}
		if !c.purposeHealth.isCoolingDown(nextKey) {
			return true
		}
	}
	return false
}

// request keeps reasoning controls local to this candidate and its schema retry.
// DisableThinking must not restore an off level filtered by the connection.
func (c modelCandidate) request(effective *assistantwire.ModelEffort) ai.Request {
	if c.requestedEffort == "" {
		return ai.Request{}
	}
	req := ai.Request{OnEffort: func(level string) { *effective = assistantwire.ModelEffort(level) }}
	return req.WithRequestedEffort(string(c.requestedEffort), c.config.ReasoningEffort)
}

// runCandidates makes c on each of chain in turn until one answers with something (that matches the schema, with
// one). Each has c's timeout, the whole call at most modelCallTimeoutMost.
func (s *Component) runCandidates(ctx context.Context, purpose, who string, c CheckedCall, chain []modelCandidate) (assistantwire.ModelCompleteResult, error) {
	callCtx, cancel := context.WithTimeout(ctx, modelCallTimeoutMost)
	defer cancel()
	deadline, _ := callCtx.Deadline()
	var usage assistantwire.ModelUsage
	var attempts []assistantwire.ModelAttempt
	var skippedPrimary PurposeHealthKey
	started := time.Now()
	for i, cand := range chain {
		attemptStarted := time.Now()
		before := usage
		var out assistantwire.ModelCompleteResult
		var outcome string
		var effort assistantwire.ModelEffort
		var err error
		left := time.Until(deadline)
		switch {
		case cand.problem != "":
			outcome = "unavailable"
			data, _ := json.Marshal(assistantwire.ModelNotOffered{Model: cand.model})
			err = &rpc.Error{Code: assistantwire.CodeModelUnavailable, Message: "model.complete: " + cand.model + ": " + cand.problem, Data: data}
		case ctx.Err() != nil:
			outcome = "not tried"
			err = &rpc.Error{Code: assistantwire.CodeModelTimeout, Message: "model.complete: the call was cancelled"}
		case left <= 0:
			outcome = "not tried"
			err = &rpc.Error{Code: assistantwire.CodeModelTimeout, Message: "model.complete: no time left for it"}
		default:
			if imgErr := s.checkModelImageSupport(callCtx, cand.id, cand.config, c.hasImages); imgErr != nil {
				outcome = "image input unsupported"
				err = imgErr
				break
			}
			candModel := cmp.Or(cand.config.Model, cand.model)
			candKey := PurposeHealthKey{Purpose: purpose, Provider: cand.id, Model: candModel}
			termKey := terminalCooldownKey{Provider: cand.id, Model: candModel}
			s.terminalCooldownDuration(ctx)
			termDecision, termToken := s.terminalCooldown.Acquire(termKey)
			if termDecision == PurposeRouteProbe {
				if pause := ai.Held(cand.config); pause != nil {
					s.terminalCooldown.DeferProbeUntil(termKey, termToken, pause.Until)
					termDecision = purposeRouteFallback
				} else if s.viaMachineUnavailable(ctx, cand.config.ViaMachine) {
					s.terminalCooldown.DeferProbeUntil(termKey, termToken, time.Time{})
					termDecision = purposeRouteFallback
				}
			}
			if termDecision == PurposeRouteProbe {
				client := s.countedClientWithHealth(purpose, "", cand.id, cand.config, candKey, false, 0, false, true, termToken)
				out, outcome, err = s.attemptModel(callCtx, client, c, cand.request(&effort), min(c.Timeout, left), &usage)
			} else if termDecision == purposeRouteFallback {
				outcome = "terminal_cooldown"
				cdErr := s.terminalCooldown.CooldownError(termKey)
				if cdErr == nil {
					cdErr = ai.ModelUnavailableError()
				}
				// Code the skip as model_unavailable here: a one-candidate chain returns this error straight to the
				// RPC peer, and rpc only stamps a non-empty code for an *rpc.Error (otherwise the closed wire code
				// set arrives empty). Multi-candidate attempts read the same code via attemptOf.
				err = &rpc.Error{Code: assistantwire.CodeModelUnavailable, Message: "model.complete: " + cand.model + ": " + cdErr.Error()}
			} else {
				decision, probeToken := s.purposeHealth.Acquire(candKey)
				if decision == PurposeRouteProbe {
					if pause := ai.Held(cand.config); pause != nil {
						s.purposeHealth.deferProbeUntil(candKey, probeToken, pause.Until)
						decision, probeToken = purposeRouteFallback, 0
					} else if s.viaMachineUnavailable(ctx, cand.config.ViaMachine) {
						s.purposeHealth.deferProbeUntil(candKey, probeToken, time.Time{})
						decision, probeToken = purposeRouteFallback, 0
					}
				}
				if decision == purposeRouteFallback && s.hasRunnableCandidateAfter(purpose, chain[i+1:], c.hasImages) {
					if skippedPrimary.Provider == "" {
						skippedPrimary = candKey
					}
					outcome = "circuit_open"
					err = &rpc.Error{Code: assistantwire.CodeModelUnavailable, Message: "model.complete: " + cand.model + ": circuit open"}
					break
				}
				isProbe := decision == PurposeRouteProbe
				degraded := decision == purposeRouteFallback
				if degraded {
					s.purposeHealth.clearActiveFallback(candKey)
				}
				client := s.countedClientWithHealth(purpose, "", cand.id, cand.config, candKey, isProbe, probeToken, degraded, false, 0)
				out, outcome, err = s.attemptModel(callCtx, client, c, cand.request(&effort), min(c.Timeout, left), &usage)
			}
			if err == nil && c.schema == nil && strings.TrimSpace(out.Text) == "" {
				outcome = "empty"
				err = &rpc.Error{Code: assistantwire.CodeModelFailed, Message: "model.complete: the reply was empty"}
			}
		}
		s.host.Logf("assistant: %s model call%s candidate %d/%d %s via %s: %s in %s, %d request(s), %d input + %d output tokens",
			who, labelPart(c.P.Label), i+1, len(chain), cand.model, cmp.Or(cand.provider, "-"), outcome,
			time.Since(attemptStarted).Round(time.Millisecond), usage.Requests-before.Requests,
			usage.InputTokens-before.InputTokens, usage.OutputTokens-before.OutputTokens)
		if err == nil {
			if skippedPrimary.Provider != "" {
				fbLabel := cand.id
				if m := cmp.Or(cand.config.Model, cand.model); m != "" {
					fbLabel += "/" + m
				}
				s.purposeHealth.NoteFallbackRouted(skippedPrimary, fbLabel, s.host.Logf)
			}
			out.Usage, out.Candidate, out.Attempts = usage, cand.model, attempts
			out.Effort = effort
			s.host.Logf("assistant: %s model call%s answered by candidate %s (%s) after %d failed, in %s, %d request(s), %d input + %d output tokens (cache read %d, written %d)",
				who, labelPart(c.P.Label), cand.model, out.Model, len(attempts), time.Since(started).Round(time.Millisecond), usage.Requests,
				usage.InputTokens, usage.OutputTokens, usage.CacheReadInputTokens, usage.CacheCreationInputTokens)
			return out, nil
		}
		a := attemptOf(cand.model, err)
		a.Effort = effort
		a.Seconds = time.Since(attemptStarted).Round(time.Millisecond).Seconds()
		a.Usage = usageSince(before, usage)
		attempts = append(attempts, a)
		if isContentPolicyRefusal(err) && !c.continueOnRefusal {
			s.host.Logf("assistant: %s model call%s: stopping candidate chain after candidate %d/%d %s refused in %s, %d request(s), %d input + %d output tokens",
				who, labelPart(c.P.Label), i+1, len(chain), cand.model, time.Since(started).Round(time.Millisecond),
				usage.Requests, usage.InputTokens, usage.OutputTokens)
			return assistantwire.ModelCompleteResult{}, err
		}
		if len(chain) == 1 { // one candidate fails as a call without candidates would: its own code and data
			return assistantwire.ModelCompleteResult{}, err
		}
	}
	parts := make([]string, len(attempts))
	for i, a := range attempts {
		parts[i] = a.Model + ": " + a.Code + " (" + strings.TrimPrefix(a.Message, "model.complete: ") + ")"
	}
	s.host.Logf("assistant: %s model call%s: every candidate failed in %s, %d request(s), %d input + %d output tokens: %s",
		who, labelPart(c.P.Label), time.Since(started).Round(time.Millisecond), usage.Requests, usage.InputTokens, usage.OutputTokens,
		strings.Join(parts, "; "))
	data, _ := json.Marshal(assistantwire.ModelCandidatesFailed{Attempts: attempts, Usage: usage})
	return assistantwire.ModelCompleteResult{}, &rpc.Error{Code: assistantwire.CodeModelCandidatesFailed, Message: "model.complete: every candidate failed: " + strings.Join(parts, "; "), Data: data}
}

// isContentPolicyRefusal reports whether err is a model content-policy refusal
// (CodeModelRefused RPC error or ai.ErrRefused sentinel) rather than an availability failure.
func isContentPolicyRefusal(err error) bool {
	if errors.Is(err, ai.ErrRefused) {
		return true
	}
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == assistantwire.CodeModelRefused
}

// usageSince is what was spent from before to now.
func usageSince(before, now assistantwire.ModelUsage) assistantwire.ModelUsage {
	return assistantwire.ModelUsage{InputTokens: now.InputTokens - before.InputTokens, OutputTokens: now.OutputTokens - before.OutputTokens,
		CacheReadInputTokens:     now.CacheReadInputTokens - before.CacheReadInputTokens,
		CacheCreationInputTokens: now.CacheCreationInputTokens - before.CacheCreationInputTokens, Requests: now.Requests - before.Requests}
}

// attemptOf is the failed attempt of model with err (an *rpc.Error from attemptModel or runCandidates).
func attemptOf(model string, err error) assistantwire.ModelAttempt {
	a := assistantwire.ModelAttempt{Model: model, Code: assistantwire.CodeModelFailed, Message: err.Error()}
	var re *rpc.Error
	if errors.As(err, &re) {
		a.Code, a.Message = re.Code, re.Message
		if re.Code == assistantwire.CodeModelPaused {
			var pause assistantwire.ModelPause
			if json.Unmarshal(re.Data, &pause) == nil {
				a.Until = pause.Until
			}
		}
	}
	return a
}

// noteRequested remembers that the extension sent models, for Settings: written when the list is new or its last use
// is older than candidatesRequestedRefresh, the most recent candidatesRequestedMost kept. Failing to write never
// fails the call.
func (c *Component) noteRequested(ctx context.Context, purpose string, models []string) {
	st := c.host.Store()
	if st == nil {
		return
	}
	c.models.requestedMu.Lock()
	defer c.models.requestedMu.Unlock()
	var list []requestedChain
	if _, err := st.Setting(ctx, requestedKey(purpose), &list); err != nil {
		c.host.Logf("assistant: candidates of %s: %v", purpose, err)
		return
	}
	now := time.Now().UTC()
	i := slices.IndexFunc(list, func(r requestedChain) bool { return slices.Equal(r.Models, models) })
	if i >= 0 && now.Sub(list[i].LastUsed) < candidatesRequestedRefresh {
		return
	}
	if i >= 0 {
		list = slices.Delete(list, i, i+1)
	}
	list = append([]requestedChain{{Models: slices.Clone(models), LastUsed: now}}, list...)
	if len(list) > candidatesRequestedMost {
		list = list[:candidatesRequestedMost]
	}
	if err := st.PutSetting(ctx, requestedKey(purpose), list); err != nil {
		c.host.Logf("assistant: candidates of %s: %v", purpose, err)
	}
}

// purposeCandidates is what Settings shows of an API purpose's candidates. Extensions also see requested chains;
// a built-in purpose's off mode means its single binding, as before.
func (s *Component) purposeCandidates(ctx context.Context, purpose string, setting *CandidateSetting, effective assistantwire.ModelBinding) *modelCandidates {
	lang := s.RequestCtxLang(ctx)
	extension := isExtensionPurpose(purpose)
	mode, modes := candidatesOff, []string{candidatesOff, CandidatesCustom}
	if extension {
		mode, modes = candidatesExtension, []string{candidatesExtension, candidatesOff, CandidatesCustom}
	}
	out := &modelCandidates{Mode: mode, DirectProviderIDs: []string{}, Custom: []candidateRow{}, Requested: []requestedChainView{},
		Modes: modes, Most: assistantwire.ModelCandidatesMost}
	if setting != nil {
		out.Mode = cmp.Or(setting.Mode, mode)
		for _, b := range setting.Custom {
			view := candidateView(s.pickedCandidate(ctx, b, lang))
			view.ConfiguredModel = &b.Model
			out.Custom = append(out.Custom, view)
		}
	}
	if extension {
		if st := s.host.Store(); st != nil {
			var list []requestedChain
			if _, err := MemoSetting(ctx, st, requestedKey(purpose), &list); err == nil {
				for _, r := range list {
					chain := requestedChainView{Models: []candidateRow{}, LastUsed: r.LastUsed}
					for _, m := range r.Models {
						c := s.offeredCandidate(ctx, effective, assistantwire.ModelCandidate{Model: m}, lang)
						chain.Models = append(chain.Models, candidateView(c))
					}
					out.Requested = append(out.Requested, chain)
				}
			}
		}
	}
	return out
}

func candidateView(c modelCandidate) candidateRow {
	return candidateRow{Model: c.model, Provider: c.id, ProviderName: c.provider, Available: c.problem == "", Problem: c.problem}
}

// patchCandidates reads PATCH's candidates: null uses only the purpose's binding (or an extension's own lists).
// A custom list is an ordered set of direct providers and optional model ids.
func (s *Component) patchCandidates(ctx context.Context, p ModelPurpose, raw json.RawMessage) (*CandidateSetting, error) {
	if !modelCandidatePurpose(p) {
		return nil, i18n.Err("assistant-models.err_candidates_extension_only")
	}
	if string(raw) == "null" {
		return nil, nil
	}
	var in struct {
		Mode   string `json:"mode"`
		Custom []struct {
			Provider string `json:"provider"`
			Model    string `json:"model"`
		} `json:"custom"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, i18n.Err("assistant-models.err_candidates_invalid")
	}
	extension := isExtensionPurpose(p.ID)
	mode := in.Mode
	if mode == "" && !extension {
		mode = candidatesOff
	}
	switch mode {
	case candidatesExtension, "":
		if !extension || len(in.Custom) > 0 {
			return nil, i18n.Err("assistant-models.err_candidates_invalid")
		}
		return nil, nil
	case candidatesOff:
		if len(in.Custom) > 0 {
			return nil, i18n.Err("assistant-models.err_candidates_invalid")
		}
		if !extension {
			return nil, nil
		}
		return &CandidateSetting{Mode: candidatesOff}, nil
	case CandidatesCustom:
	default:
		return nil, i18n.Err("assistant-models.err_candidates_invalid")
	}
	if len(in.Custom) == 0 || len(in.Custom) > assistantwire.ModelCandidatesMost {
		return nil, i18n.Err("assistant-models.err_candidates_count", i18n.Args{"most": assistantwire.ModelCandidatesMost})
	}
	out := &CandidateSetting{Mode: CandidatesCustom}
	for _, e := range in.Custom {
		if !slices.Contains(p.ProviderIDs, e.Provider) {
			return nil, i18n.Err("assistant-models.err_provider_unsupported")
		}
		if err := CheckModelID(e.Model); err != nil {
			return nil, err
		}
		b := assistantwire.ModelBinding{Provider: e.Provider, Model: e.Model}
		if slices.Contains(out.Custom, b) {
			return nil, i18n.Err("assistant-models.err_candidates_invalid")
		}
		if c := s.pickedCandidate(ctx, b, ""); c.problem != "" {
			return nil, i18n.Err("assistant-models.err_candidates_not_callable", i18n.Args{"provider": e.Provider})
		}
		out.Custom = append(out.Custom, b)
	}
	return out, nil
}
