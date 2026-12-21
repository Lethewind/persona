package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Provider-environment rule core moved to agentexec/modelswitch; these root
// aliases preserve the node call sites and white-box tests.

var addNoProxy = modelswitch.AddNoProxy
var anthropicEndpoint = modelswitch.AnthropicEndpoint
var claudeKnows = modelswitch.ClaudeKnows
var configuredClaudeRoute = modelswitch.ConfiguredClaudeRoute
var declaredModelID = modelswitch.DeclaredModelID
var envClearFor = modelswitch.EnvClearFor
var envLine = modelswitch.EnvLine
var envList = modelswitch.EnvList
var inheritedOutputClear = modelswitch.InheritedOutputClear
var isDefaultAlias = modelswitch.IsDefaultAlias
var isTierAlias = modelswitch.IsTierAlias
var launchEffort = modelswitch.LaunchEffort
var launchEnvFor = modelswitch.LaunchEnvFor
var launcherDefaultEffort = modelswitch.LauncherDefaultEffort
var launcherEnvOverrides = modelswitch.LauncherEnvOverrides
var launcherEnvVars = modelswitch.LauncherEnvVars
var launcherProxyVars = modelswitch.LauncherProxyVars
var legacyEnvClear = modelswitch.LegacyEnvClear
var managedBaseURL = modelswitch.ManagedBaseURL

const markedWindow = modelswitch.MarkedWindow

var matchesManagedDefault = modelswitch.MatchesManagedDefault

const maxOutputEnv = modelswitch.MaxOutputEnv

var mergeNoProxy = modelswitch.MergeNoProxy
var mergesNoProxy = modelswitch.MergesNoProxy
var modelArg = modelswitch.ModelArg
var noEffortModels = modelswitch.NoEffortModels

const oneMillionSuffix = modelswitch.OneMillionSuffix

var otherSpelling = modelswitch.OtherSpelling
var outputLimit = modelswitch.OutputLimit
var outputLimits = modelswitch.OutputLimits

const outputMarkEnv = modelswitch.OutputMarkEnv

var outputTokens = modelswitch.OutputTokens

var perStartEnv = modelswitch.PerStartEnv
var pinnedEnv = modelswitch.PinnedEnv
var planTier = modelswitch.PlanTier
var providerAliasModel = modelswitch.ProviderAliasModel
var providerEnv = modelswitch.ProviderEnv
var providerEnvClear = modelswitch.ProviderEnvClear
var providerModel = modelswitch.ProviderModel
var providerModelArg = modelswitch.ProviderModelArg
var providerShaped = modelswitch.ProviderShaped
var proxyEnvClear = modelswitch.ProxyEnvClear

const refusalFallbackModels = modelswitch.RefusalFallbackModels

var resolveTierFor = modelswitch.ResolveTierFor
var sdkModel = modelswitch.SdkModel
var sessionModel = modelswitch.SessionModel
var sessionModelFor = modelswitch.SessionModelFor
var sessionOutput = modelswitch.SessionOutput

const standardWindow = modelswitch.StandardWindow

var tierModelVars = modelswitch.TierModelVars
var unknownModelOutputCap = modelswitch.UnknownModelOutputCap
var unpinnedOutput = modelswitch.UnpinnedOutput
var withInheritedNoProxy = modelswitch.WithInheritedNoProxy
var withMarkerFor = modelswitch.WithMarkerFor
var withoutEnv = modelswitch.WithoutEnv

func (n *Node) claudeModelArg(launcher, model string) string {
	if l, ok := n.managedLauncher(launcher); ok {
		return providerModelArg(l, model)
	}
	return model
}

func (n *Node) resolveClaudeModelArg(ctx context.Context, launcher, model string) (string, error) {
	if model == "" {
		return "", nil
	}
	resolved := n.claudeModelArg(launcher, model)
	if resolved != "" || isDefaultAlias(model) {
		return resolved, nil
	}
	if l, ok := n.managedLauncher(launcher); ok && matchesManagedDefault(l, model) {
		return "", nil
	}
	return "", refusal("assistant_model_unresolved",
		i18n.T(i18n.From(ctx), "rpc-errors.assistant_model_unresolved", i18n.Args{"model": model, "launcher": launcher}),
		map[string]any{"model": model, "launcher": launcher, "retryable": false})
}
