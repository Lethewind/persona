package policy

import (
	"context"
	"testing"
	"time"
)

func intPtr(v int) *int { return &v }

func baseReq() Request {
	return Request{
		SchemaVersion: SchemaVersion,
		TodoID:        "todo-1",
		Revision:      "rev-1",
		AttemptID:     "att-1",
		PolicyVersion: "p1",
		ActionKey:     "key-1",
		Phase:         PhaseInitial,
		Signal:        SignalNone,
		AllowedRoutes: []string{RouteSeed, RouteSolMax, RouteNeonHigh, RouteNeonXHigh, RouteAstra, RouteOpus55},
	}
}

// TestInitialRoutesTable replays every deliverable row of the routing table.
func TestInitialRoutesTable(t *testing.T) {
	cases := []struct {
		name       string
		taskType   string
		wantAction string
		wantRoute  string
		wantReason string
	}{
		{"complex architecture -> neon_xhigh", TypeArchitecture, ActionRoute, RouteNeonXHigh, ReasonComplexArchitecture},
		{"complex plan -> neon_xhigh", TypeComplexPlan, ActionRoute, RouteNeonXHigh, ReasonComplexPlan},
		{"standard plan -> seed", TypePlan, ActionRoute, RouteSeed, ReasonStandardPlan},
		{"development -> seed", TypeDevelopment, ActionRoute, RouteSeed, ReasonDevelopment},
		{"frontend coding -> seed", TypeFrontend, ActionRoute, RouteSeed, ReasonFrontendCoding},
		{"review -> seed", TypeReview, ActionRoute, RouteSeed, ReasonCodeReview},
		{"visual -> neon_high", TypeVisual, ActionRoute, RouteNeonHigh, ReasonVisualDesign},
		{"diagnose -> seed", TypeDiagnose, ActionRoute, RouteSeed, ReasonDiagnosis},
		{"research keeps original", TypeResearch, ActionKeep, "", ReasonResearchKeep},
		{"unknown keeps original", TypeUnknown, ActionKeep, "", ReasonUnknownClassification},
		{"empty type keeps original", "", ActionKeep, "", ReasonUnknownClassification},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := baseReq()
			req.TaskType = tc.taskType
			got := Decide(req)
			if got.Action != tc.wantAction || got.Route != tc.wantRoute || got.Reason != tc.wantReason {
				t.Fatalf("Decide = %+v, want action=%s route=%s reason=%s", got, tc.wantAction, tc.wantRoute, tc.wantReason)
			}
			if got.ActionKey != req.ActionKey || got.Revision != req.Revision || got.PolicyVersion != req.PolicyVersion {
				t.Fatalf("correlation fields not echoed: %+v", got)
			}
			if got.SchemaVersion != SchemaVersion {
				t.Fatalf("schema_version = %d", got.SchemaVersion)
			}
		})
	}
}

// TestSameCoreResearchVsComplexPlan is the same-core contrast required by
// batch 4: both may arrive with a core role, but only complex_plan enters the
// architecture chain. Research must stay on the original core dispatch.
func TestSameCoreResearchVsComplexPlan(t *testing.T) {
	research := baseReq()
	research.TaskType = TypeResearch
	gotResearch := Decide(research)
	if gotResearch.Action != ActionKeep || gotResearch.Route != "" {
		t.Fatalf("core research must keep original dispatch, got %+v", gotResearch)
	}

	complexPlan := baseReq()
	complexPlan.TaskType = TypeComplexPlan
	gotComplex := Decide(complexPlan)
	if gotComplex.Action != ActionRoute || gotComplex.Route != RouteNeonXHigh {
		t.Fatalf("core complex_plan must route to neon_xhigh, got %+v", gotComplex)
	}

	architecture := baseReq()
	architecture.TaskType = TypeArchitecture
	gotArch := Decide(architecture)
	if gotArch.Route != RouteNeonXHigh {
		t.Fatalf("architecture must route to neon_xhigh, got %+v", gotArch)
	}
}

// TestExplicitLockPrecedence covers shutdown/manual lock and explicit choice:
// a locked snapshot never changes the dispatch even when the type is high tier.
func TestExplicitLockPrecedence(t *testing.T) {
	for _, tt := range []struct {
		name string
		lock bool
	}{
		{"locked architecture keeps", true},
		{"unlocked architecture routes", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := baseReq()
			req.TaskType = TypeArchitecture
			req.Locked = tt.lock
			got := Decide(req)
			if tt.lock {
				if got.Action != ActionKeep || got.Reason != ReasonLockedKeep {
					t.Fatalf("locked must keep with locked reason, got %+v", got)
				}
			} else if got.Action != ActionRoute || got.Route != RouteNeonXHigh {
				t.Fatalf("unlocked must route, got %+v", got)
			}
		})
	}
}

// TestAllowedRoutesGate verifies the whitelist/preset gating and the missing
// preset safe fallback for tiers that lack the chain.
func TestAllowedRoutesGate(t *testing.T) {
	t.Run("preferred missing from preset keeps", func(t *testing.T) {
		req := baseReq()
		req.TaskType = TypeArchitecture
		// Revision 95 architecture preset absent on this tier: only seed allowed.
		req.AllowedRoutes = []string{RouteSeed, RouteSolMax}
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonRouteNotAllowed {
			t.Fatalf("want route_not_allowed keep, got %+v", got)
		}
	})
	t.Run("empty allowed routes keeps", func(t *testing.T) {
		req := baseReq()
		req.TaskType = TypeDevelopment
		req.AllowedRoutes = nil
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonNoAllowedRoutes {
			t.Fatalf("want no_allowed_routes keep, got %+v", got)
		}
	})
	t.Run("unknown alias keeps", func(t *testing.T) {
		req := baseReq()
		req.TaskType = TypeDevelopment
		req.AllowedRoutes = []string{"seed", "gpt-unknown-9"}
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonInvalidRouteAlias {
			t.Fatalf("want invalid_route_alias keep, got %+v", got)
		}
	})
}

// TestQualityFailureCountRules replays batch 3: missing count and zero are not
// escalation; 1 retries; 2 hands off to the next chain tier; 3+ stays.
func TestQualityFailureCountRules(t *testing.T) {
	identity := func(req Request) Request {
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TriggerID = "event-1"
		req.FailureID = "defect-1"
		return req
	}

	t.Run("missing count never guesses", func(t *testing.T) {
		req := identity(baseReq())
		req.TaskType = TypeDevelopment
		req.QualityFailures = nil
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonQualityCountMissing {
			t.Fatalf("missing count must keep, got %+v", got)
		}
	})
	t.Run("zero is not a failure", func(t *testing.T) {
		req := identity(baseReq())
		req.TaskType = TypeDevelopment
		req.QualityFailures = intPtr(0)
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonQualityCountZero {
			t.Fatalf("zero must keep, got %+v", got)
		}
	})
	t.Run("negative count invalid keeps", func(t *testing.T) {
		req := identity(baseReq())
		req.QualityFailures = intPtr(-1)
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonQualityCountInvalid {
			t.Fatalf("negative must keep, got %+v", got)
		}
	})
	t.Run("first failure retries same route", func(t *testing.T) {
		req := identity(baseReq())
		req.TaskType = TypeDevelopment
		req.CurrentRoute = RouteSeed
		req.QualityFailures = intPtr(1)
		got := Decide(req)
		if got.Action != ActionRetry || got.Route != "" || got.Reason != ReasonQualityRetryFirst {
			t.Fatalf("first failure must retry without route, got %+v", got)
		}
	})
	t.Run("second failure escalates seed to sol_max", func(t *testing.T) {
		req := identity(baseReq())
		req.TaskType = TypeDevelopment
		req.CurrentRoute = RouteSeed
		req.QualityFailures = intPtr(2)
		got := Decide(req)
		if got.Action != ActionHandoff || got.Route != RouteSolMax || got.Reason != ReasonQualityEscalateSecond {
			t.Fatalf("second failure must handoff to sol_max, got %+v", got)
		}
	})
	t.Run("second architecture failure escalates neon_xhigh to astra", func(t *testing.T) {
		req := identity(baseReq())
		req.TaskType = TypeArchitecture
		req.CurrentRoute = RouteNeonXHigh
		req.QualityFailures = intPtr(2)
		got := Decide(req)
		if got.Action != ActionHandoff || got.Route != RouteAstra {
			t.Fatalf("architecture second failure must handoff to astra, got %+v", got)
		}
	})
	t.Run("second visual failure escalates neon_high to opus_5_5", func(t *testing.T) {
		req := identity(baseReq())
		req.TaskType = TypeVisual
		req.CurrentRoute = RouteNeonHigh
		req.QualityFailures = intPtr(2)
		got := Decide(req)
		if got.Action != ActionHandoff || got.Route != RouteOpus55 {
			t.Fatalf("visual second failure must handoff to opus_5_5, got %+v", got)
		}
	})
	t.Run("third and later stay", func(t *testing.T) {
		for _, n := range []int{3, 4, 10} {
			req := identity(baseReq())
			req.TaskType = TypeDevelopment
			req.CurrentRoute = RouteSolMax
			req.QualityFailures = intPtr(n)
			got := Decide(req)
			if got.Action != ActionKeep || got.Reason != ReasonQualityStayAfter {
				t.Fatalf("n=%d must stay, got %+v", n, got)
			}
		}
	})
	t.Run("missing identity rejects execution action", func(t *testing.T) {
		req := baseReq()
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TaskType = TypeDevelopment
		req.QualityFailures = intPtr(1)
		// trigger/failure ids empty
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonExecutionIdentityMissing {
			t.Fatalf("missing identity must keep, got %+v", got)
		}
	})
}

// TestQualityWhitelistFailClosed replays review finding P1: on the second
// quality failure an omitted or empty allowed_routes list must keep (never
// read as "all routes allowed" and hand off), while a non-empty list that
// omits the next tier keeps with the not-allowed reason. A list that contains
// the next tier is the legitimate handoff control.
func TestQualityWhitelistFailClosed(t *testing.T) {
	qualityTwo := func(allowed []string) Request {
		req := baseReq()
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TaskType = TypeDevelopment
		req.CurrentRoute = RouteSeed
		req.QualityFailures = intPtr(2)
		req.TriggerID = "event-1"
		req.FailureID = "defect-1"
		req.AllowedRoutes = allowed
		return req
	}

	t.Run("omitted whitelist keeps", func(t *testing.T) {
		req := qualityTwo(nil)
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonNoAllowedRoutes || got.Route != "" {
			t.Fatalf("omitted whitelist must fail closed, got %+v", got)
		}
	})
	t.Run("empty whitelist keeps", func(t *testing.T) {
		req := qualityTwo([]string{})
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonNoAllowedRoutes || got.Route != "" {
			t.Fatalf("empty whitelist must fail closed, got %+v", got)
		}
	})
	// Contract line 51: the first failure is a non-route retry ("1 retry",
	// route empty); only the second failure needs a whitelisted next tier.
	// An omitted/empty whitelist therefore must NOT block the first retry.
	t.Run("omitted whitelist still retries first failure", func(t *testing.T) {
		req := qualityTwo(nil)
		req.QualityFailures = intPtr(1)
		got := Decide(req)
		if got.Action != ActionRetry || got.Route != "" || got.Reason != ReasonQualityRetryFirst {
			t.Fatalf("first retry must not be whitelist-gated, got %+v", got)
		}
	})
	t.Run("empty whitelist still retries first failure", func(t *testing.T) {
		req := qualityTwo([]string{})
		req.QualityFailures = intPtr(1)
		got := Decide(req)
		if got.Action != ActionRetry || got.Route != "" || got.Reason != ReasonQualityRetryFirst {
			t.Fatalf("first retry must not be whitelist-gated, got %+v", got)
		}
	})
	t.Run("whitelist without next tier keeps", func(t *testing.T) {
		req := qualityTwo([]string{RouteSeed})
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonNextRouteNotAllowed || got.Route != "" {
			t.Fatalf("next tier absent must keep, got %+v", got)
		}
	})
	t.Run("whitelist containing next tier hands off", func(t *testing.T) {
		req := qualityTwo([]string{RouteSeed, RouteSolMax})
		got := Decide(req)
		if got.Action != ActionHandoff || got.Route != RouteSolMax || got.Reason != ReasonQualityEscalateSecond {
			t.Fatalf("valid whitelist must hand off to sol_max, got %+v", got)
		}
	})
	t.Run("architecture empty whitelist keeps", func(t *testing.T) {
		req := baseReq()
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TaskType = TypeArchitecture
		req.CurrentRoute = RouteNeonXHigh
		req.QualityFailures = intPtr(2)
		req.TriggerID = "e"
		req.FailureID = "f"
		req.AllowedRoutes = nil
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonNoAllowedRoutes {
			t.Fatalf("architecture empty whitelist must keep, got %+v", got)
		}
	})
}

// TestInvalidTaskTypeQualityFallback replays review finding P2: an
// unrecognized task_type must stay distinct from the valid "unknown" enum and
// must block both the first-failure retry and the second-failure handoff. An
// explicit, valid unknown still follows the route-independent retry rule.
func TestInvalidTaskTypeQualityFallback(t *testing.T) {
	execQuality := func(n int, taskType string, allowed []string) Request {
		req := baseReq()
		req.Phase = PhaseExecution
		req.Signal = SignalQuality
		req.TaskType = taskType
		req.CurrentRoute = RouteSeed
		req.QualityFailures = intPtr(n)
		req.TriggerID = "event-1"
		req.FailureID = "defect-1"
		req.AllowedRoutes = allowed
		return req
	}

	t.Run("invalid type blocks first retry", func(t *testing.T) {
		got := Decide(execQuality(1, "super-architecture-x", []string{RouteSeed, RouteSolMax}))
		if got.Action != ActionKeep || got.Reason != ReasonInvalidTaskType || got.Route != "" {
			t.Fatalf("invalid type must keep before retry, got %+v", got)
		}
	})
	t.Run("invalid type blocks second handoff", func(t *testing.T) {
		got := Decide(execQuality(2, "super-architecture-x", []string{RouteSeed, RouteSolMax}))
		if got.Action != ActionKeep || got.Reason != ReasonInvalidTaskType || got.Route != "" {
			t.Fatalf("invalid type must keep before handoff, got %+v", got)
		}
	})
	t.Run("invalid type with missing count still reports invalid type", func(t *testing.T) {
		req := execQuality(0, "super-architecture-x", nil)
		req.QualityFailures = nil
		got := Decide(req)
		if got.Reason != ReasonInvalidTaskType {
			t.Fatalf("invalid type must be reported first, got %+v", got)
		}
	})
	t.Run("valid unknown still retries on first failure", func(t *testing.T) {
		got := Decide(execQuality(1, TypeUnknown, []string{RouteSeed, RouteSolMax}))
		if got.Action != ActionRetry || got.Reason != ReasonQualityRetryFirst {
			t.Fatalf("explicit unknown is a valid enum and first failure still retries, got %+v", got)
		}
	})
	t.Run("valid unknown second failure has no chain and keeps", func(t *testing.T) {
		got := Decide(execQuality(2, TypeUnknown, []string{RouteSeed, RouteSolMax}))
		if got.Action != ActionKeep || got.Reason != ReasonNoNextRoute {
			t.Fatalf("unknown has no chain and must keep, got %+v", got)
		}
	})
	t.Run("invalid type at initial phase still classifies as unknown keep", func(t *testing.T) {
		req := baseReq()
		req.TaskType = "super-architecture-x"
		got := Decide(req)
		if got.Action != ActionKeep || got.Reason != ReasonUnknownClassification {
			t.Fatalf("initial invalid type keeps as unknown classification, got %+v", got)
		}
	})
}

// TestStallObservationOnly replays contract batch 8 (overriding batch 3): in
// every mode and regardless of confirmation, identity completeness or chain
// depth, a stall signal is observation-only. The plugin must always keep with
// an empty route and never hand off, retry or escalate.
func TestStallObservationOnly(t *testing.T) {
	taskTypes := []string{TypeDiagnose, TypeArchitecture, TypeDevelopment, TypeVisual, TypePlan}
	currentRoutes := []string{RouteSeed, RouteNeonXHigh, RouteNeonHigh, ""}
	for _, tt := range []struct {
		name      string
		confirmed bool
		identity  bool
	}{
		{"unconfirmed without identity", false, false},
		{"unconfirmed with identity", false, true},
		{"confirmed without identity", true, false},
		{"confirmed with complete identity and next tier", true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, taskType := range taskTypes {
				for _, current := range currentRoutes {
					req := baseReq()
					req.Phase = PhaseExecution
					req.Signal = SignalStalled
					req.TaskType = taskType
					req.CurrentRoute = current
					req.StallConfirmed = tt.confirmed
					if tt.identity {
						req.TriggerID = "event-1"
						req.FailureID = "defect-1"
					}
					got := Decide(req)
					if got.Action != ActionKeep || got.Route != "" {
						t.Fatalf("stall task=%s current=%s confirmed=%v identity=%v: want keep with empty route, got %+v",
							taskType, current, tt.confirmed, tt.identity, got)
					}
					if got.Reason != ReasonStalledObservationOnly {
						t.Fatalf("stall task=%s: want %s, got %s", taskType, ReasonStalledObservationOnly, got.Reason)
					}
				}
			}
		})
	}
}

// TestStallDoesNotTouchQualityCounter is the invariant that a stall signal must
// not be converted into or counted as a quality failure: feeding the same
// snapshot with signal=stalled versus signal=quality keeps the quality rule
// independent, and a stall response never carries a route even when a quality
// count is also present on the request.
func TestStallDoesNotTouchQualityCounter(t *testing.T) {
	req := baseReq()
	req.Phase = PhaseExecution
	req.Signal = SignalStalled
	req.TaskType = TypeDevelopment
	req.CurrentRoute = RouteSeed
	req.StallConfirmed = true
	req.TriggerID = "e1"
	req.FailureID = "f1"
	// A quality count riding along must not turn the stall into an escalation.
	req.QualityFailures = intPtr(2)
	got := Decide(req)
	if got.Action != ActionKeep || got.Route != "" || got.Reason != ReasonStalledObservationOnly {
		t.Fatalf("stall with quality count must stay observation-only keep, got %+v", got)
	}

	// The quality path itself is unchanged by the batch-8 stall lockdown.
	q := baseReq()
	q.Phase = PhaseExecution
	q.Signal = SignalQuality
	q.TaskType = TypeDevelopment
	q.CurrentRoute = RouteSeed
	q.TriggerID = "e2"
	q.FailureID = "f2"
	q.QualityFailures = intPtr(2)
	qGot := Decide(q)
	if qGot.Action != ActionHandoff || qGot.Route != RouteSolMax {
		t.Fatalf("quality second failure must still handoff, got %+v", qGot)
	}
}

// TestOutOfOrderSignals checks phase/signal ordering: quality or stalled
// signals arriving at initial/review decision points never escalate.
func TestOutOfOrderSignals(t *testing.T) {
	for _, phase := range []string{PhaseInitial, PhaseReview} {
		for _, signal := range []string{SignalQuality, SignalStalled} {
			req := baseReq()
			req.Phase = phase
			req.Signal = signal
			req.TaskType = TypeDevelopment
			req.QualityFailures = intPtr(2)
			req.StallConfirmed = true
			got := Decide(req)
			if got.Action != ActionKeep || got.Reason != ReasonExecutionSignalOutOfPhase {
				t.Fatalf("phase=%s signal=%s must be out-of-phase keep, got %+v", phase, signal, got)
			}
		}
	}
}

// TestMixedTaskRejudgedPerPhase proves the plugin is stateless and each phase
// re-declares its type: a frontend first dispatch is rejudged as frontend in
// execution, then a later review phase carrying a new visual type does not
// inherit the frontend route.
func TestMixedTaskRejudgedPerPhase(t *testing.T) {
	// Phase 1: frontend coding first dispatch -> seed.
	first := baseReq()
	first.Phase = PhaseInitial
	first.TaskType = TypeFrontend
	if got := Decide(first); got.Route != RouteSeed {
		t.Fatalf("frontend first route = %s", got.Route)
	}

	// Phase 2: quality second failure on the frontend stage -> sol_max.
	rework := baseReq()
	rework.Phase = PhaseExecution
	rework.TaskType = TypeFrontend
	rework.Signal = SignalQuality
	rework.CurrentRoute = RouteSeed
	rework.QualityFailures = intPtr(2)
	rework.TriggerID = "e2"
	rework.FailureID = "f2"
	if got := Decide(rework); got.Action != ActionHandoff || got.Route != RouteSolMax {
		t.Fatalf("frontend rework = %+v", got)
	}

	// Phase 3: a new visual deliverable in a later stage is re-declared and
	// must not inherit seed/sol_max from the frontend stage.
	visual := baseReq()
	visual.Phase = PhaseInitial
	visual.TaskType = TypeVisual
	if got := Decide(visual); got.Route != RouteNeonHigh {
		t.Fatalf("later visual stage must rejudge to neon_high, got %+v", got)
	}
}

// TestInvalidEnvelopeFallsBack covers schema/phase/signal/type validation.
func TestInvalidEnvelopeFallsBack(t *testing.T) {
	t.Run("wrong schema", func(t *testing.T) {
		req := baseReq()
		req.SchemaVersion = 2
		if got := Decide(req); got.Reason != ReasonUnsupportedSchema {
			t.Fatalf("got %s", got.Reason)
		}
	})
	t.Run("missing phase", func(t *testing.T) {
		req := baseReq()
		req.Phase = ""
		if got := Decide(req); got.Reason != ReasonMissingPhase {
			t.Fatalf("got %s", got.Reason)
		}
	})
	t.Run("bad phase", func(t *testing.T) {
		req := baseReq()
		req.Phase = "live"
		if got := Decide(req); got.Reason != ReasonInvalidPhase {
			t.Fatalf("got %s", got.Reason)
		}
	})
	t.Run("bad signal", func(t *testing.T) {
		req := baseReq()
		req.Signal = "weird"
		if got := Decide(req); got.Reason != ReasonInvalidSignal {
			t.Fatalf("got %s", got.Reason)
		}
	})
	t.Run("illegal task type becomes unknown keep", func(t *testing.T) {
		req := baseReq()
		req.TaskType = "super-architecture-x"
		if got := Decide(req); got.Action != ActionKeep || got.Reason != ReasonUnknownClassification {
			t.Fatalf("got %+v", got)
		}
	})
}

// TestTimeoutAndCancellationFallback verifies the context guard used by the
// tool layer.
func TestTimeoutAndCancellationFallback(t *testing.T) {
	t.Run("cancelled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := baseReq()
		req.TaskType = TypeArchitecture
		got := DecideContext(ctx, req)
		if got.Action != ActionKeep || got.Reason != ReasonCancelledFallback {
			t.Fatalf("cancelled ctx must fallback keep, got %+v", got)
		}
	})
	t.Run("deadline exceeded maps to timeout", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		req := baseReq()
		req.TaskType = TypeArchitecture
		got := DecideContext(ctx, req)
		if got.Action != ActionKeep || got.Reason != ReasonTimeoutFallback {
			t.Fatalf("expired deadline must fallback keep, got %+v", got)
		}
	})
	t.Run("background context decides normally", func(t *testing.T) {
		req := baseReq()
		req.TaskType = TypeArchitecture
		got := DecideContext(context.Background(), req)
		if got.Action != ActionRoute || got.Route != RouteNeonXHigh {
			t.Fatalf("background ctx should route, got %+v", got)
		}
	})
}
