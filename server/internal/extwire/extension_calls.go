package extwire

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// These methods run in the extension process.
const (
	MethodAuthRelayComplete = "auth_relay.complete"
	MethodSecretsDescribe   = "secrets.describe"
	MethodSecretsResolve    = "secrets.resolve"
	MethodSecretsStore      = "secrets.store"
	// The lark_token_providers calls (docs/extensions/lark-token-providers.md): only the manager makes them.
	MethodLarkTokensTenant     = "lark_tokens.tenant"
	MethodLarkTokensUser       = "lark_tokens.user"
	MethodLarkTokensEndpoint   = "lark_tokens.endpoint"
	MethodUIAction             = "ui.action"
	MethodUIQuery              = "ui.query"
	MethodUIImage              = "ui.image"
	MethodSettingsCheck        = "settings.check"
	MethodShortcutRun          = "shortcut.run"
	MethodOffloadCancel        = "offload.cancel"
	MethodMemoryEntries        = "memory.entries"
	MethodMemoryTensionBrief   = "memory.tension_brief"
	MethodMemoryLedgerFeedback = "memory.ledger_feedback"
	EventMemoryChanged         = "memory.changed"
	MethodAuthStatus           = "auth.status"
	MethodAuthStep             = "auth.step"
	MethodAuthLogout           = "auth.logout"

	MethodUIPageDispose        = "ui.page.dispose"
	MethodUIPageSuspend        = "ui.page.suspend"
	MethodUIPageSupported      = "ui.page.supported"
	MethodAssistantCredentials = "assistant.credentials"
	MethodAssistantSummary     = "assistant.summary"
	MethodAssistantGateRules   = "assistant.gate_rules"

	MethodProviderModels       = "provider.models"
	MethodModelChannelDescribe = "model_channel.describe"
	EventModelChannelChanged   = "model_channel.changed"
	MethodUpgradePrepare       = "upgrade.prepare"
	MethodUpgradeHealth        = "upgrade.health"

	// Cross-extension authenticated JSON-RPC methods (docs/extensions/hostmodule/xcall.md).
	MethodXCallInvoke   = "xcall.invoke"
	MethodXCallDispatch = "xcall.dispatch"

	// ModelChannelDescribeTimeout bounds one model_channel.describe RPC call.
	ModelChannelDescribeTimeout = 10 * time.Second
	// ModelChannelDescribeMaxBytes caps one model_channel.describe response payload (512 KiB).
	ModelChannelDescribeMaxBytes = 512 << 10

	// Cross-extension RPC host bounds.
	XCallMaxDepth             = 4
	XCallDefaultHostTimeout   = 10 * time.Second
	XCallMaxHostTimeout       = 30 * time.Second
	XCallMaxPayloadBytes      = 256 << 10
	XCallMaxSchemaBytes       = 64 << 10
	XCallMaxServicesPerTarget = 64
	XCallMaxMethodsPerService = 64
	XCallMaxAllowedCallers    = 64
	XCallServiceNameMost      = 48
	XCallMethodNameMost       = 64
	XCallInvocationIDMost     = 128
)

var (
	AuthRelayCompleteMethod = buswire.Method[wire.AuthRelayCompleteParams, wire.AuthRelayResult]{Name: MethodAuthRelayComplete}
	SecretsDescribeMethod   = buswire.Method[wire.SecretsDescribeParams, wire.SecretsDescribeResult]{Name: MethodSecretsDescribe}
	SecretsResolveMethod    = buswire.Method[wire.SecretsResolveParams, wire.SecretsResolveResult]{Name: MethodSecretsResolve}
	SecretStoreMethod       = buswire.Method[wire.SecretStoreParams, wire.SecretStoreResult]{Name: MethodSecretsStore}

	LarkTokensTenantMethod   = buswire.Method[wire.LarkTenantTokenParams, wire.LarkTenantTokenResult]{Name: MethodLarkTokensTenant}
	LarkTokensUserMethod     = buswire.Method[wire.LarkUserTokenParams, wire.LarkUserTokenResult]{Name: MethodLarkTokensUser}
	LarkTokensEndpointMethod = buswire.Method[wire.LarkEndpointParams, wire.LarkEndpointResult]{Name: MethodLarkTokensEndpoint}
	UIImageMethod            = buswire.Method[wire.UIImageParams, wire.UIImage]{Name: MethodUIImage}
	UIQueryMethod            = buswire.Method[wire.UIQueryParams, wire.UIQueryResult]{Name: MethodUIQuery}
	SettingsCheckMethod      = buswire.Method[wire.SettingsCheckParams, wire.SettingsCheckResult]{Name: MethodSettingsCheck}
	ShortcutRunMethod        = buswire.Method[wire.ShortcutRunParams, wire.ShortcutResult]{Name: MethodShortcutRun}
	OffloadCancelMethod      = buswire.Method[wire.OffloadJobParams, buswire.None]{Name: MethodOffloadCancel}
	// The caller checks the raw page size and shape before decoding entries.
	MemoryEntriesMethod = buswire.Method[wire.MemoryEntriesParams, json.RawMessage]{Name: MethodMemoryEntries}
	// Strongly typed bindings for SDK and test consumers. The manager's transport uses the raw variants so it can
	// enforce its response-byte ceiling before accepting a result.
	MemoryTensionBriefMethod      = buswire.Method[wire.MemoryTensionBriefParams, wire.MemoryTensionBriefResult]{Name: MethodMemoryTensionBrief}
	MemoryTensionBriefRawMethod   = buswire.Method[wire.MemoryTensionBriefParams, json.RawMessage]{Name: MethodMemoryTensionBrief}
	MemoryLedgerFeedbackMethod    = buswire.Method[wire.MemoryLedgerFeedbackParams, wire.MemoryLedgerFeedbackResult]{Name: MethodMemoryLedgerFeedback}
	MemoryLedgerFeedbackRawMethod = buswire.Method[wire.MemoryLedgerFeedbackParams, json.RawMessage]{Name: MethodMemoryLedgerFeedback}

	AuthStatusMethod = buswire.Method[buswire.None, wire.AuthStatus]{Name: MethodAuthStatus}
	AuthStepMethod   = buswire.Method[wire.AuthStepParams, wire.AuthPrompt]{Name: MethodAuthStep}
	AuthLogoutMethod = buswire.Method[buswire.None, wire.AuthStatus]{Name: MethodAuthLogout}

	UIPageDisposeMethod   = buswire.Method[UIPageSessionParams, buswire.None]{Name: MethodUIPageDispose}
	UIPageSuspendMethod   = buswire.Method[UIPageSessionParams, buswire.None]{Name: MethodUIPageSuspend}
	UIPageSupportedMethod = buswire.Method[buswire.None, UIPageSupportedResult]{Name: MethodUIPageSupported}

	AssistantCredentialsMethod = buswire.Method[AssistantCredentialsParams, AssistantCredentialsResult]{Name: MethodAssistantCredentials}
	AssistantSummaryMethod     = buswire.Method[AssistantSummaryParams, AssistantSummaryResult]{Name: MethodAssistantSummary}
	AssistantGateRulesMethod   = buswire.Method[wire.AssistantGateRulesParams, wire.AssistantGateRulesResult]{Name: MethodAssistantGateRules}

	ProviderModelsMethod = buswire.Method[ProviderModelsParams, ProviderModelsResult]{Name: MethodProviderModels}
	// ModelChannelDescribeMethod calls an extension's model_channel.describe handler.
	ModelChannelDescribeMethod = buswire.Method[wire.ModelChannelDescribeParams, wire.ModelChannelSpec]{Name: MethodModelChannelDescribe}
	// ModelChannelDescribeRawMethod lets the caller enforce ModelChannelDescribeMaxBytes and strict decoding before accepting a spec.
	ModelChannelDescribeRawMethod = buswire.Method[wire.ModelChannelDescribeParams, json.RawMessage]{Name: MethodModelChannelDescribe}
	UpgradePrepareMethod          = buswire.Method[UpgradePrepareParams, UpgradeCheckResult]{Name: MethodUpgradePrepare}
	UpgradeHealthMethod           = buswire.Method[buswire.None, UpgradeCheckResult]{Name: MethodUpgradeHealth}

	XCallInvokeMethod   = buswire.Method[XCallInvokeParams, XCallInvokeResult]{Name: MethodXCallInvoke}
	XCallDispatchMethod = buswire.Method[XCallDispatchParams, XCallDispatchResult]{Name: MethodXCallDispatch}
)

// UIPageSessionParams identifies the mounted page to suspend or dispose.
type UIPageSessionParams struct {
	Session string `json:"session"`
}

// UIPageSupportedResult lists the contributions that support component pages.
type UIPageSupportedResult struct {
	Contributions []string `json:"contributions"`
}

// AssistantCredentialsParams optionally targets the provider for a command gate.
type AssistantCredentialsParams struct {
	Contribution string `json:"contribution,omitempty"`
}

// AssistantCredentialsResult carries the gate's environment variables.
type AssistantCredentialsResult struct {
	Env map[string]string `json:"env"`
}

// AssistantSummaryParams carries the text to rewrite and the optional target.
type AssistantSummaryParams struct {
	Contribution string `json:"contribution,omitempty"`
	Summary      string `json:"summary"`
}

// AssistantSummaryResult carries the rewritten text.
type AssistantSummaryResult struct {
	Summary string `json:"summary"`
}

// ProviderModelsParams optionally targets a provider's dynamic model list.
type ProviderModelsParams struct {
	Contribution string `json:"contribution,omitempty"`
}

// ProviderModelsResult lists the models the extension provides.
type ProviderModelsResult struct {
	Models []ProviderModel `json:"models"`
}

// UpgradePrepareParams tells the running extension which versions and data directory are involved.
type UpgradePrepareParams struct {
	DataDir string `json:"data_dir"`
	From    string `json:"from"`
	To      string `json:"to"`
}

// UpgradeCheckOutcome is the three-state result of an extension upgrade check.
type UpgradeCheckOutcome uint8

const (
	UpgradeCheckUnset    UpgradeCheckOutcome = iota // ok was omitted or null
	UpgradeCheckOK                                  // ok was true
	UpgradeCheckRejected                            // ok was false
)

// Valid reports whether the outcome is one of the three declared values.
func (o UpgradeCheckOutcome) Valid() bool { return o <= UpgradeCheckRejected }

// MarshalJSON writes the value of the legacy ok field.
func (o UpgradeCheckOutcome) MarshalJSON() ([]byte, error) {
	switch o {
	case UpgradeCheckUnset:
		return []byte("null"), nil
	case UpgradeCheckOK:
		return []byte("true"), nil
	case UpgradeCheckRejected:
		return []byte("false"), nil
	}
	return nil, fmt.Errorf("invalid upgrade check outcome %d", o)
}

// UnmarshalJSON decodes a boolean or null into its corresponding outcome.
func (o *UpgradeCheckOutcome) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*o = UpgradeCheckUnset
		return nil
	}
	var ok bool
	if err := json.Unmarshal(data, &ok); err != nil {
		return err
	}
	*o = UpgradeCheckRejected
	if ok {
		*o = UpgradeCheckOK
	}
	return nil
}

// UpgradeCheckResult is the reply to upgrade.prepare or upgrade.health.
type UpgradeCheckResult struct {
	Outcome UpgradeCheckOutcome
	Detail  string

	okWasNull bool
	detailSet bool
}

// Rejected reports whether the extension explicitly returned ok: false.
func (r UpgradeCheckResult) Rejected() bool { return r.Outcome == UpgradeCheckRejected }

// Keep the wire struct anonymous to retain the JSON decoder's existing field error text.
type upgradeCheckResultJSON = struct {
	OK     *UpgradeCheckOutcome `json:"ok,omitempty"`
	Detail *string              `json:"error,omitempty"`
}

// UnmarshalJSON reads the optional ok and error fields.
func (r *UpgradeCheckResult) UnmarshalJSON(data []byte) error {
	// An omitted ok leaves this pointer alone. An explicit null clears it.
	unset := UpgradeCheckUnset
	wire := upgradeCheckResultJSON{OK: &unset}
	if err := json.Unmarshal(data, &wire); err != nil {
		// The outcome's bool decoder can return a type error without the surrounding field name.
		if fieldErr, ok := err.(*json.UnmarshalTypeError); ok && fieldErr.Field == "" && fieldErr.Type.Kind() == reflect.Bool {
			fieldErr.Field = "ok"
		}
		return err
	}
	*r = UpgradeCheckResult{okWasNull: wire.OK == nil, detailSet: wire.Detail != nil}
	if wire.OK != nil {
		r.Outcome = *wire.OK
	}
	if wire.Detail != nil {
		r.Detail = *wire.Detail
	}
	return nil
}

// MarshalJSON preserves an explicit null ok and an explicit empty error.
func (r UpgradeCheckResult) MarshalJSON() ([]byte, error) {
	var wire upgradeCheckResultJSON
	if r.Outcome != UpgradeCheckUnset || r.okWasNull {
		wire.OK = &r.Outcome
	}
	if r.Detail != "" || r.detailSet {
		wire.Detail = &r.Detail
	}
	return json.Marshal(wire)
}

// XCallRuntimeKind names the execution plane of an extension caller.
// Version 1 admits only hub runtimes and explicitly refuses node callers.
type XCallRuntimeKind string

const (
	XCallRuntimeHub  XCallRuntimeKind = "hub"
	XCallRuntimeNode XCallRuntimeKind = "node"
)

// Valid reports whether k is one of the closed runtime kinds.
func (k XCallRuntimeKind) Valid() bool {
	return k == XCallRuntimeHub || k == XCallRuntimeNode
}

// XCallSideEffect declares whether a service method can cause external side effects.
type XCallSideEffect string

const (
	XCallSideEffectNone     XCallSideEffect = "none"
	XCallSideEffectExternal XCallSideEffect = "external"
)

// Valid reports whether s is one of the closed side-effect declarations.
func (s XCallSideEffect) Valid() bool {
	return s == XCallSideEffectNone || s == XCallSideEffectExternal
}

// XCallServiceName identifies one versioned service exported by an extension.
type XCallServiceName string

// Valid reports whether n is a bounded lowercase service name.
func (n XCallServiceName) Valid() bool {
	if len(n) == 0 || len(n) > XCallServiceNameMost || n[0] < 'a' || n[0] > 'z' {
		return false
	}
	for i := 1; i < len(n); i++ {
		c := n[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// XCallMethodName identifies one RPC method within a declared service.
type XCallMethodName string

// Valid reports whether n is a bounded lowercase method name.
func (n XCallMethodName) Valid() bool {
	if len(n) == 0 || len(n) > XCallMethodNameMost || n[0] < 'a' || n[0] > 'z' {
		return false
	}
	for i := 1; i < len(n); i++ {
		c := n[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

// XCallInvocationID correlates one cross-extension RPC call across caller, host and target.
type XCallInvocationID string

// Valid reports whether id is nonempty, bounded and safe for structured logs.
func (id XCallInvocationID) Valid() bool {
	if len(id) == 0 || len(id) > XCallInvocationIDMost {
		return false
	}
	for _, r := range id {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._:-", r) {
			continue
		}
		return false
	}
	return true
}

// XCallCallToken is a host-issued opaque token binding one in-flight xcall.dispatch
// to the nested xcall.invoke that continues its call chain. It carries no identity:
// the host binds it to the authenticated caller (extension, generation, run).
type XCallCallToken string

// Valid reports whether t is a bounded opaque host call token.
func (t XCallCallToken) Valid() bool {
	if len(t) == 0 || len(t) > 64 {
		return false
	}
	for _, r := range t {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

// XCallGeneration identifies one active enablement generation of an extension runtime.
// Zero is never active.
type XCallGeneration uint64

// Valid reports whether g identifies an active enablement generation.
func (g XCallGeneration) Valid() bool { return g != 0 }

// XCallErrorCode is the closed set of host-level failure codes for cross-extension RPC.
type XCallErrorCode string

const (
	XCallErrDisabled           XCallErrorCode = "xcall_disabled"
	XCallErrInvalidRequest     XCallErrorCode = "invalid_request"
	XCallErrInvalidResponse    XCallErrorCode = "invalid_response"
	XCallErrNodeCallerRefused  XCallErrorCode = "node_caller_refused"
	XCallErrDependencyRequired XCallErrorCode = "dependency_required"
	XCallErrVersionMismatch    XCallErrorCode = "version_mismatch"
	XCallErrServiceNotFound    XCallErrorCode = "service_not_found"
	XCallErrMethodNotFound     XCallErrorCode = "method_not_found"
	XCallErrCallerNotAllowed   XCallErrorCode = "caller_not_allowed"
	XCallErrCycleDetected      XCallErrorCode = "cycle_detected"
	XCallErrDepthExceeded      XCallErrorCode = "depth_exceeded"
	XCallErrTimeout            XCallErrorCode = "timeout"
	XCallErrTargetFenced       XCallErrorCode = "target_fenced"
	XCallErrTargetUnavailable  XCallErrorCode = "target_unavailable"
	XCallErrHandlerFailed      XCallErrorCode = "handler_failed"
	XCallErrCallTokenRequired  XCallErrorCode = "call_token_required"
	XCallErrCallTokenInvalid   XCallErrorCode = "call_token_invalid"
)

// Valid reports whether c is a declared cross-extension RPC error code.
func (c XCallErrorCode) Valid() bool {
	switch c {
	case XCallErrDisabled, XCallErrInvalidRequest, XCallErrInvalidResponse, XCallErrNodeCallerRefused,
		XCallErrDependencyRequired, XCallErrVersionMismatch, XCallErrServiceNotFound, XCallErrMethodNotFound,
		XCallErrCallerNotAllowed, XCallErrCycleDetected, XCallErrDepthExceeded, XCallErrTimeout,
		XCallErrTargetFenced, XCallErrTargetUnavailable, XCallErrHandlerFailed,
		XCallErrCallTokenRequired, XCallErrCallTokenInvalid:
		return true
	default:
		return false
	}
}

// XCallPayload is a schema-validated JSON object payload carried in a cross-extension RPC request or reply.
type XCallPayload json.RawMessage

// MarshalJSON encodes p as raw JSON.
func (p XCallPayload) MarshalJSON() ([]byte, error) {
	return json.RawMessage(p).MarshalJSON()
}

// UnmarshalJSON stores raw JSON bytes into p.
func (p *XCallPayload) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(p).UnmarshalJSON(data)
}

// XCallSchemaDocument is a declared JSON Schema document constraining a method's request or response object.
type XCallSchemaDocument json.RawMessage

// MarshalJSON encodes s as raw JSON.
func (s XCallSchemaDocument) MarshalJSON() ([]byte, error) {
	return json.RawMessage(s).MarshalJSON()
}

// UnmarshalJSON stores raw JSON bytes into s.
func (s *XCallSchemaDocument) UnmarshalJSON(data []byte) error {
	return (*json.RawMessage)(s).UnmarshalJSON(data)
}

// XCallCallerIdentity is the authenticated caller identity injected by the host into xcall.dispatch.
type XCallCallerIdentity struct {
	Extension    wireids.ExtensionID `json:"extension"`
	Runtime      XCallRuntimeKind    `json:"runtime"`
	Generation   XCallGeneration     `json:"generation"`
	Run          string              `json:"run,omitempty"`
	Version      string              `json:"version,omitempty"`
	InvocationID XCallInvocationID   `json:"invocation_id"`
	Depth        int                 `json:"depth"`
}

// XCallInvokeParams is the caller-to-host request for xcall.invoke.
// Caller identity is never accepted in this struct; the host injects it from the authenticated runtime.
type XCallInvokeParams struct {
	Target       wireids.ExtensionID `json:"target"`
	Service      XCallServiceName    `json:"service"`
	Version      string              `json:"version,omitempty"`
	Method       XCallMethodName     `json:"method"`
	Params       XCallPayload        `json:"params"`
	TimeoutMS    int64               `json:"timeout_ms,omitempty"`
	InvocationID XCallInvocationID   `json:"invocation_id,omitempty"`
	// CallToken echoes the host-issued token of the xcall.dispatch this nested
	// call continues. It is optional only when the host can disambiguate the
	// caller's single in-flight dispatch; it carries no caller identity.
	CallToken XCallCallToken `json:"call_token,omitempty"`
}

// XCallInvokeResult is the host-to-caller reply for xcall.invoke.
type XCallInvokeResult struct {
	Target           wireids.ExtensionID `json:"target"`
	Service          XCallServiceName    `json:"service"`
	ServiceVersion   string              `json:"service_version"`
	Method           XCallMethodName     `json:"method"`
	TargetGeneration XCallGeneration     `json:"target_generation"`
	Result           XCallPayload        `json:"result"`
}

// XCallDispatchParams is the host-to-target request for xcall.dispatch.
type XCallDispatchParams struct {
	Service          XCallServiceName    `json:"service"`
	ServiceVersion   string              `json:"service_version"`
	Method           XCallMethodName     `json:"method"`
	Caller           XCallCallerIdentity `json:"caller"`
	TargetGeneration XCallGeneration     `json:"target_generation"`
	TimeoutMS        int64               `json:"timeout_ms"`
	Params           XCallPayload        `json:"params"`
	// CallToken is the host-issued opaque token the target may echo on a
	// nested xcall.invoke so the host inherits the real call chain and deadline.
	CallToken XCallCallToken `json:"call_token,omitempty"`
}

// XCallDispatchResult is the target-to-host reply for xcall.dispatch.
type XCallDispatchResult struct {
	Result XCallPayload `json:"result"`
}

// XCallError is the structured error detail attached to failed cross-extension RPC calls.
type XCallError struct {
	Code      XCallErrorCode `json:"code"`
	Message   string         `json:"message"`
	Retryable bool           `json:"retryable"`
}

// XCallDependency declares that a caller extension depends on target within VersionRange.
type XCallDependency struct {
	Target       wireids.ExtensionID `json:"target"`
	VersionRange string              `json:"version_range,omitempty"`
}

// XCallMethodDeclaration declares one schema-validated RPC method exported by a service.
type XCallMethodDeclaration struct {
	Name           XCallMethodName       `json:"name"`
	RequestSchema  XCallSchemaDocument   `json:"request_schema"`
	ResponseSchema XCallSchemaDocument   `json:"response_schema"`
	AllowedCallers []wireids.ExtensionID `json:"allowed_callers"`
	TimeoutMS      int64                 `json:"timeout_ms"`
	SideEffect     XCallSideEffect       `json:"side_effect"`
}

// XCallServiceDeclaration declares one versioned JSON-RPC service hosted by an extension.
type XCallServiceDeclaration struct {
	Extension        wireids.ExtensionID      `json:"extension"`
	ExtensionVersion string                   `json:"extension_version"`
	Service          XCallServiceName         `json:"service"`
	ServiceVersion   string                   `json:"service_version"`
	Methods          []XCallMethodDeclaration `json:"methods"`
}

// XCallCallerDeclaration declares one hub-hosted caller extension and its declared dependencies.
type XCallCallerDeclaration struct {
	Extension wireids.ExtensionID `json:"extension"`
	Version   string              `json:"version"`
	Runtime   XCallRuntimeKind    `json:"runtime"`
	Run       string              `json:"run,omitempty"`
	Depends   []XCallDependency   `json:"depends,omitempty"`
}
