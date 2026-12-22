// Package policy implements the stateless dispatch policy decision described in
// dispatch-contract.md (batches 1-7). It is pure judgement: it never reads
// configuration, touches the network or the filesystem, and never executes
// anything. The hub owns settings, authorization, leases, waiting and the
// original dispatch path. Every uncertain or invalid input resolves to
// action=keep so the hub falls back to its existing logic.
package policy

import "context"

// PolicyVersion is the rule set version this build implements. The request's
// policy_version is an opaque hub-generated value and is echoed verbatim; this
// constant documents the rules, it is not substituted for the echo.
const PolicyVersion = "v1"

// SchemaVersion is the only request schema version understood.
const SchemaVersion = 1

// Phases.
const (
	PhaseInitial   = "initial"
	PhaseReview    = "review"
	PhaseExecution = "execution"
)

// Signals.
const (
	SignalNone     = "none"
	SignalProgress = "progress"
	SignalExternal = "external"
	SignalDecision = "decision"
	SignalStalled  = "stalled"
	SignalQuality  = "quality"
)

// Task types from the trusted plan classification (contract batch 4). The
// plugin never classifies raw text: it only maps these structured enums.
const (
	TypeArchitecture = "architecture"
	TypeComplexPlan  = "complex_plan"
	TypePlan         = "plan"
	TypeResearch     = "research"
	TypeDevelopment  = "development"
	TypeFrontend     = "frontend"
	TypeReview       = "review"
	TypeVisual       = "visual"
	TypeDiagnose     = "diagnose"
	TypeUnknown      = "unknown"
)

// Route aliases (contract batch 1).
const (
	RouteSeed      = "seed"
	RouteSolMax    = "sol_max"
	RouteNeonHigh  = "neon_high"
	RouteNeonXHigh = "neon_xhigh"
	RouteAstra     = "astra"
	RouteOpus55    = "opus_5_5"
)

// Actions.
const (
	ActionKeep    = "keep"
	ActionRoute   = "route"
	ActionWait    = "wait"
	ActionAsk     = "ask"
	ActionRetry   = "retry"
	ActionHandoff = "handoff"
)

// Stable reason codes. Strings are part of the hub/shadow contract: do not
// rename or reuse them.
const (
	ReasonComplexArchitecture       = "complex_architecture"
	ReasonComplexPlan               = "complex_plan"
	ReasonStandardPlan              = "standard_plan"
	ReasonDevelopment               = "development"
	ReasonFrontendCoding            = "frontend_coding"
	ReasonCodeReview                = "code_review"
	ReasonVisualDesign              = "visual_design"
	ReasonDiagnosis                 = "diagnosis"
	ReasonResearchKeep              = "research_keep"
	ReasonUnknownClassification     = "unknown_classification_keep"
	ReasonLockedKeep                = "locked_keep"
	ReasonNoAllowedRoutes           = "no_allowed_routes_keep"
	ReasonRouteNotAllowed           = "route_not_allowed_keep"
	ReasonInvalidRouteAlias         = "invalid_route_alias_keep"
	ReasonUnsupportedSchema         = "unsupported_schema_keep"
	ReasonMissingPhase              = "phase_missing_keep"
	ReasonInvalidPhase              = "invalid_phase_keep"
	ReasonInvalidSignal             = "invalid_signal_keep"
	ReasonInvalidTaskType           = "invalid_task_type_keep"
	ReasonExecutionSignalOutOfPhase = "execution_signal_out_of_phase_keep"
	ReasonQualityCountMissing       = "quality_count_missing_keep"
	ReasonQualityCountZero          = "quality_count_zero_keep"
	ReasonQualityCountInvalid       = "quality_count_invalid_keep"
	ReasonQualityRetryFirst         = "quality_retry_first"
	ReasonQualityEscalateSecond     = "quality_escalate_second"
	ReasonQualityStayAfter          = "quality_stay_after_escalation"
	// Batch 8 observation week: every stall signal, confirmed or not and in
	// any mode, is observation-only. The plugin may never escalate on stall.
	ReasonStalledObservationOnly   = "stalled_observation_only_keep"
	ReasonStalledUnconfirmed       = "stalled_unconfirmed_keep"
	ReasonNoNextRoute              = "no_next_route_keep"
	ReasonNextRouteNotInChain      = "next_route_not_in_chain_keep"
	ReasonNextRouteNotAllowed      = "next_route_not_allowed_keep"
	ReasonExecutionIdentityMissing = "execution_identity_missing_keep"
	ReasonProgressKeep             = "progress_continue_keep"
	ReasonExternalKeep             = "external_wait_owned_by_hub_keep"
	ReasonDecisionKeep             = "decision_owned_by_hub_keep"
	ReasonSignalNoneKeep           = "no_signal_keep"
	ReasonTimeoutFallback          = "policy_timeout_fallback_keep"
	ReasonCancelledFallback        = "policy_cancelled_fallback_keep"
	ReasonPanicFallback            = "policy_panic_fallback_keep"
	ReasonBadRequestFallback       = "bad_request_keep"
)

// Request is the single dispatch.decide request object (snake_case JSON).
// Opaque version fields are echoed verbatim. QualityFailures is a pointer so
// "absent" and zero stay distinguishable (contract batch 3).
type Request struct {
	SchemaVersion       int      `json:"schema_version"`
	TodoID              string   `json:"todo_id"`
	Revision            string   `json:"revision"`
	AttemptID           string   `json:"attempt_id"`
	RequirementsVersion string   `json:"requirements_version"`
	PolicyVersion       string   `json:"policy_version"`
	ActionKey           string   `json:"action_key"`
	Phase               string   `json:"phase"`
	TaskType            string   `json:"task_type"`
	Signal              string   `json:"signal"`
	AllowedRoutes       []string `json:"allowed_routes"`
	CurrentRoute        string   `json:"current_route"`
	Locked              bool     `json:"locked"`

	// Batch 3 execution fields. Absent on older initial requests.
	QualityFailures *int   `json:"quality_failures,omitempty"`
	StallConfirmed  bool   `json:"stall_confirmed"`
	TriggerID       string `json:"trigger_id"`
	FailureID       string `json:"failure_id"`
}

// Response is the single JSON object the tool returns as text.
type Response struct {
	SchemaVersion int    `json:"schema_version"`
	ActionKey     string `json:"action_key"`
	Revision      string `json:"revision"`
	PolicyVersion string `json:"policy_version"`
	Action        string `json:"action"`
	Route         string `json:"route"`
	Reason        string `json:"reason"`
}

// routeChain is the ordered escalation chain for a deliverable class. The first
// entry is the preferred first dispatch; later entries are the next tiers.
// Research and unknown have no chain: they keep the original dispatch.
var routeChain = map[string][]string{
	TypeArchitecture: {RouteNeonXHigh, RouteAstra},
	TypeComplexPlan:  {RouteNeonXHigh, RouteAstra},
	TypePlan:         {RouteSeed, RouteSolMax},
	TypeDevelopment:  {RouteSeed, RouteSolMax},
	TypeFrontend:     {RouteSeed, RouteSolMax},
	TypeReview:       {RouteSeed, RouteSolMax},
	TypeVisual:       {RouteNeonHigh, RouteOpus55},
	TypeDiagnose:     {RouteSeed, RouteNeonHigh},
}

// reasonForType maps a classified type to its stable first-route reason.
var reasonForType = map[string]string{
	TypeArchitecture: ReasonComplexArchitecture,
	TypeComplexPlan:  ReasonComplexPlan,
	TypePlan:         ReasonStandardPlan,
	TypeDevelopment:  ReasonDevelopment,
	TypeFrontend:     ReasonFrontendCoding,
	TypeReview:       ReasonCodeReview,
	TypeVisual:       ReasonVisualDesign,
	TypeDiagnose:     ReasonDiagnosis,
}

var knownRoutes = map[string]bool{
	RouteSeed: true, RouteSolMax: true, RouteNeonHigh: true,
	RouteNeonXHigh: true, RouteAstra: true, RouteOpus55: true,
}

var knownPhases = map[string]bool{
	PhaseInitial: true, PhaseReview: true, PhaseExecution: true,
}

var knownSignals = map[string]bool{
	SignalNone: true, SignalProgress: true, SignalExternal: true,
	SignalDecision: true, SignalStalled: true, SignalQuality: true,
}

var knownTaskTypes = map[string]bool{
	TypeArchitecture: true, TypeComplexPlan: true, TypePlan: true,
	TypeResearch: true, TypeDevelopment: true, TypeFrontend: true,
	TypeReview: true, TypeVisual: true, TypeDiagnose: true, TypeUnknown: true,
}

// Keep builds a keep response echoing the opaque correlation fields.
func Keep(req Request, reason string) Response {
	return Response{
		SchemaVersion: SchemaVersion,
		ActionKey:     req.ActionKey,
		Revision:      req.Revision,
		PolicyVersion: req.PolicyVersion,
		Action:        ActionKeep,
		Route:         "",
		Reason:        reason,
	}
}

// Decide is the pure entry point. It never returns an error: every refusal is
// a keep proposal with a stable reason, which is exactly the safe fallback the
// hub applies by using its original dispatch logic.
func Decide(req Request) Response {
	return DecideContext(context.Background(), req)
}

// DecideContext is Decide with cancellation/deadline awareness. A cancelled or
// expired context is a timeout fallback keep before any rule runs.
func DecideContext(ctx context.Context, req Request) Response {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			reason := ReasonTimeoutFallback
			if err == context.Canceled {
				reason = ReasonCancelledFallback
			}
			return Keep(req, reason)
		}
	}
	return decide(req)
}

func decide(req Request) Response {
	if req.SchemaVersion != SchemaVersion {
		return Keep(req, ReasonUnsupportedSchema)
	}
	if req.Locked {
		return Keep(req, ReasonLockedKeep)
	}
	if req.Phase == "" {
		return Keep(req, ReasonMissingPhase)
	}
	if !knownPhases[req.Phase] {
		return Keep(req, ReasonInvalidPhase)
	}
	if req.Signal != "" && !knownSignals[req.Signal] {
		return Keep(req, ReasonInvalidSignal)
	}
	// An unrecognized task_type is intentionally left untouched rather than
	// rewritten to unknown. Initial/review route it through the no-chain
	// unknown-classification keep; the execution quality gate refuses it
	// before any retry/handoff (review finding P2).
	for _, r := range req.AllowedRoutes {
		if !knownRoutes[r] {
			return Keep(req, ReasonInvalidRouteAlias)
		}
	}

	switch req.Phase {
	case PhaseExecution:
		return decideExecution(req)
	case PhaseInitial, PhaseReview:
		// Quality/stall signals only exist on the execution phase. Seeing them
		// here is out-of-order input; do not escalate from a first-dispatch
		// decision point.
		if req.Signal == SignalQuality || req.Signal == SignalStalled {
			return Keep(req, ReasonExecutionSignalOutOfPhase)
		}
		return decideInitial(req)
	}
	return Keep(req, ReasonInvalidPhase)
}

// decideInitial maps a trusted deliverable type to its preferred first route.
func decideInitial(req Request) Response {
	chain, hasChain := routeChain[req.TaskType]
	if req.TaskType == TypeResearch {
		return Keep(req, ReasonResearchKeep)
	}
	if !hasChain || req.TaskType == TypeUnknown || req.TaskType == "" {
		return Keep(req, ReasonUnknownClassification)
	}
	if len(req.AllowedRoutes) == 0 {
		return Keep(req, ReasonNoAllowedRoutes)
	}
	first := chain[0]
	if !allowed(req.AllowedRoutes, first) {
		// The current tier preset lacks this chain: do not invent a route.
		return Keep(req, ReasonRouteNotAllowed)
	}
	return Response{
		SchemaVersion: SchemaVersion,
		ActionKey:     req.ActionKey,
		Revision:      req.Revision,
		PolicyVersion: req.PolicyVersion,
		Action:        ActionRoute,
		Route:         first,
		Reason:        reasonForType[req.TaskType],
	}
}

// decideExecution applies the batch 3 rework/stall rules to the authoritative
// snapshot supplied by the rework line. The plugin is stateless: it trusts the
// counts it is given and never accumulates them.
func decideExecution(req Request) Response {
	switch req.Signal {
	case SignalQuality:
		return decideQuality(req)
	case SignalStalled:
		return decideStalled(req)
	case SignalProgress:
		return Keep(req, ReasonProgressKeep)
	case SignalExternal:
		return Keep(req, ReasonExternalKeep)
	case SignalDecision:
		return Keep(req, ReasonDecisionKeep)
	case SignalNone, "":
		return Keep(req, ReasonSignalNoneKeep)
	default:
		return Keep(req, ReasonInvalidSignal)
	}
}

func decideQuality(req Request) Response {
	// Review P2: a non-empty but unrecognized task_type must stay distinct
	// from the valid "unknown" enum. It is never rewritten to unknown, and it
	// must not reach the first-failure retry (which is route-independent and
	// would otherwise fire) or the second-failure handoff. Fail closed before
	// any execution action.
	if req.TaskType != "" && !knownTaskTypes[req.TaskType] {
		return Keep(req, ReasonInvalidTaskType)
	}
	if req.QualityFailures == nil {
		// Missing count is not zero: never guess an escalation.
		return Keep(req, ReasonQualityCountMissing)
	}
	n := *req.QualityFailures
	if n < 0 {
		return Keep(req, ReasonQualityCountInvalid)
	}
	if n == 0 {
		return Keep(req, ReasonQualityCountZero)
	}
	if n == 1 {
		if !hasExecutionIdentity(req) {
			return Keep(req, ReasonExecutionIdentityMissing)
		}
		// First deduplicated quality failure: retry the same route/model.
		return Response{
			SchemaVersion: SchemaVersion,
			ActionKey:     req.ActionKey,
			Revision:      req.Revision,
			PolicyVersion: req.PolicyVersion,
			Action:        ActionRetry,
			Route:         "",
			Reason:        ReasonQualityRetryFirst,
		}
	}
	if n == 2 {
		if !hasExecutionIdentity(req) {
			return Keep(req, ReasonExecutionIdentityMissing)
		}
		next, reason := nextRoute(req)
		if next == "" {
			return Keep(req, reason)
		}
		return Response{
			SchemaVersion: SchemaVersion,
			ActionKey:     req.ActionKey,
			Revision:      req.Revision,
			PolicyVersion: req.PolicyVersion,
			Action:        ActionHandoff,
			Route:         next,
			Reason:        ReasonQualityEscalateSecond,
		}
	}
	// Third and later failures: stay and hand the decision back to the hub.
	return Keep(req, ReasonQualityStayAfter)
}

// decideStalled implements contract batch 8 (observation week, overriding the
// batch-3 stall escalation): a stall is only an observation marker owned by
// the rework line and the hub. Regardless of stall_confirmed, identity
// completeness, chain depth or mode, the plugin returns keep with no route and
// never retries, sleeps, hands off or changes counts.
func decideStalled(req Request) Response {
	return Keep(req, ReasonStalledObservationOnly)
}

// nextRoute resolves the whitelisted next tier after the current route. The
// current route must belong to the task type's chain; when it is absent the
// chain's second entry is the escalation target (the first failure already
// retried on the first tier).
func nextRoute(req Request) (string, string) {
	chain := routeChain[req.TaskType]
	if len(chain) < 2 {
		return "", ReasonNoNextRoute
	}
	idx := -1
	if req.CurrentRoute != "" {
		for i, r := range chain {
			if r == req.CurrentRoute {
				idx = i
				break
			}
		}
		if idx < 0 {
			return "", ReasonNextRouteNotInChain
		}
	} else {
		idx = 0
	}
	if idx+1 >= len(chain) {
		return "", ReasonNoNextRoute
	}
	next := chain[idx+1]
	// Review P1 fail-closed: an omitted or empty whitelist must never be read
	// as "all routes allowed" on a handoff. The initial path already refuses
	// an empty list with no_allowed_routes_keep; the second-failure path must
	// match. A non-empty list that omits the next tier is a separate refusal.
	if len(req.AllowedRoutes) == 0 {
		return "", ReasonNoAllowedRoutes
	}
	if !allowed(req.AllowedRoutes, next) {
		return "", ReasonNextRouteNotAllowed
	}
	return next, ""
}

func hasExecutionIdentity(req Request) bool {
	return req.TriggerID != "" && req.FailureID != ""
}

func allowed(list []string, want string) bool {
	for _, r := range list {
		if r == want {
			return true
		}
	}
	return false
}

// Explain returns a short stable English explanation for a reason code. It is
// the judgement-side half of the shadow explanation; the hub renders it in the
// dispatch_shadow record. Every reason the package can emit has an entry.
func Explain(reason string) string {
	if text, ok := explanations[reason]; ok {
		return text
	}
	return "unknown policy reason"
}

var explanations = map[string]string{
	ReasonComplexArchitecture:       "complex architecture design starts on native AGY Neon XHigh",
	ReasonComplexPlan:               "complex plan starts on native AGY Neon XHigh",
	ReasonStandardPlan:              "standard plan starts on Seed",
	ReasonDevelopment:               "development starts on Seed",
	ReasonFrontendCoding:            "frontend coding follows the development route and starts on Seed",
	ReasonCodeReview:                "code review starts on Seed",
	ReasonVisualDesign:              "visual design starts on native AGY Neon High",
	ReasonDiagnosis:                 "root-cause diagnosis starts on Seed",
	ReasonResearchKeep:              "ordinary research keeps the original core dispatch",
	ReasonUnknownClassification:     "missing or untrusted task type keeps the original dispatch",
	ReasonLockedKeep:                "manual lock or explicit selection takes precedence",
	ReasonNoAllowedRoutes:           "the hub supplied no allowed routes; keep the original dispatch",
	ReasonRouteNotAllowed:           "the preferred route is absent from the tier preset; keep the original dispatch",
	ReasonInvalidRouteAlias:         "the hub supplied an unknown route alias; keep the original dispatch",
	ReasonUnsupportedSchema:         "unsupported request schema version; keep the original dispatch",
	ReasonMissingPhase:              "missing phase; keep the original dispatch",
	ReasonInvalidPhase:              "unknown phase; keep the original dispatch",
	ReasonInvalidSignal:             "unknown signal; keep the original dispatch",
	ReasonInvalidTaskType:           "unrecognized task type; refuse the execution action and keep the original dispatch",
	ReasonExecutionSignalOutOfPhase: "execution signal received at a first-dispatch phase; no escalation",
	ReasonQualityCountMissing:       "quality failure count is absent; do not guess an escalation",
	ReasonQualityCountZero:          "zero quality failures; keep the current route",
	ReasonQualityCountInvalid:       "negative quality failure count; keep the original dispatch",
	ReasonQualityRetryFirst:         "first deduplicated quality failure retries on the same route",
	ReasonQualityEscalateSecond:     "second deduplicated quality failure hands off to the next tier",
	ReasonQualityStayAfter:          "after the second failure the policy stays and the hub reviews",
	ReasonStalledObservationOnly:    "stall is observation-only during the observation week; keep without intervention",
	ReasonStalledUnconfirmed:        "stall is not confirmed; no model change",
	ReasonNoNextRoute:               "no next tier exists in the chain; keep and escalate to the hub",
	ReasonNextRouteNotInChain:       "current route is outside the task chain; do not guess the next tier",
	ReasonNextRouteNotAllowed:       "next tier is not allowed by the current preset; keep",
	ReasonExecutionIdentityMissing:  "trigger or failure identity is missing; the hub must reject execution",
	ReasonProgressKeep:              "observed progress continues the current execution",
	ReasonExternalKeep:              "external wait is owned by the hub waiter",
	ReasonDecisionKeep:              "user decision is owned by the hub",
	ReasonSignalNoneKeep:            "no signal requires a proposal",
	ReasonTimeoutFallback:           "policy timed out; the hub uses its original dispatch",
	ReasonCancelledFallback:         "policy call cancelled; the hub uses its original dispatch",
	ReasonPanicFallback:             "policy judgement failed; the hub uses its original dispatch",
	ReasonBadRequestFallback:        "request could not be parsed; the hub uses its original dispatch",
}
