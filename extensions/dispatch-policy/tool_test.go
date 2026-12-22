package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/dispatch-policy/policy"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestToolNameContract pins the batch-6 name and its hub prefix/family.
func TestToolNameContract(t *testing.T) {
	if ToolName != "dispatchpolicy_decide" {
		t.Fatalf("tool name = %q", ToolName)
	}
	if !strings.HasPrefix(ToolName, "dispatchpolicy_") {
		t.Fatalf("tool name lacks id-derived prefix: %s", ToolName)
	}
	if strings.HasPrefix(ToolName, "dispatch_") {
		t.Fatalf("tool name must not use the reserved dispatch_ family: %s", ToolName)
	}
}

func callDecide(t *testing.T, args any) wire.MCPToolCallResult {
	t.Helper()
	rawArgs, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	params := wire.MCPToolCallParams{
		Contribution: ToolName,
		Args:         wire.MCPToolArguments(rawArgs),
	}
	rawParams, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	out, err := decideTool{}.call(context.Background(), rawParams)
	if err != nil {
		t.Fatalf("call returned error: %v", err)
	}
	result, ok := out.(wire.MCPToolCallResult)
	if !ok {
		t.Fatalf("result type %T", out)
	}
	return result
}

func TestCallReturnsSingleJSONText(t *testing.T) {
	args := map[string]any{
		"schema_version": 1,
		"action_key":     "k",
		"revision":       "r",
		"policy_version": "p",
		"phase":          "initial",
		"task_type":      "architecture",
		"signal":         "none",
		"locked":         false,
		"allowed_routes": []string{"neon_xhigh", "astra"},
	}
	result := callDecide(t, args)
	text := strings.TrimSpace(result.Text)
	if strings.ContainsAny(text, "\n") {
		t.Fatalf("decision text must be one JSON object without markdown/newlines: %q", text)
	}
	var resp policy.Response
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("text is not JSON: %v (%q)", err, text)
	}
	if resp.Action != policy.ActionRoute || resp.Route != policy.RouteNeonXHigh {
		t.Fatalf("unexpected response %+v", resp)
	}
	if resp.ActionKey != "k" || resp.Revision != "r" || resp.PolicyVersion != "p" {
		t.Fatalf("correlation not echoed: %+v", resp)
	}
}

func TestCallMalformedArgsFallsBackToKeep(t *testing.T) {
	// A corrupt outer envelope must still become a keep proposal.
	out, err := decideTool{}.call(context.Background(), json.RawMessage(`{not json`))
	if err != nil {
		t.Fatalf("malformed envelope must be a keep proposal, not an error: %v", err)
	}
	resp := decodeText(t, out)
	if resp.Action != policy.ActionKeep || resp.Reason != policy.ReasonBadRequestFallback {
		t.Fatalf("want bad_request keep, got %+v", resp)
	}

	// A valid envelope whose args body cannot decode also keeps.
	rawParams, _ := json.Marshal(wire.MCPToolCallParams{
		Contribution: ToolName,
		Args:         wire.MCPToolArguments(`{"schema_version":"not-an-int"}`),
	})
	out, err = decideTool{}.call(context.Background(), rawParams)
	if err != nil {
		t.Fatalf("malformed args must be a keep proposal, not an error: %v", err)
	}
	resp = decodeText(t, out)
	if resp.Action != policy.ActionKeep || resp.Reason != policy.ReasonBadRequestFallback {
		t.Fatalf("want bad_request keep, got %+v", resp)
	}
}

func TestCallWrongContributionIsNoContribution(t *testing.T) {
	rawParams, _ := json.Marshal(wire.MCPToolCallParams{Contribution: "dispatch_decide_old"})
	_, err := decideTool{}.call(context.Background(), rawParams)
	var coded *ext.Error
	if !asExtError(err, &coded) || coded.Code != wire.ErrorCodeNoContribution {
		t.Fatalf("want no_contribution coded error, got %v", err)
	}
}

func TestCallPreservesEchoOnPartialBadJSON(t *testing.T) {
	// Args that contain correlation fields but fail to fully decode because of
	// a wrong-typed field: echo what can be recovered and keep.
	args := `{"action_key":"ak-9","revision":"rev-9","policy_version":"pv-9","schema_version":"nope"}`
	rawParams, _ := json.Marshal(wire.MCPToolCallParams{
		Contribution: ToolName,
		Args:         wire.MCPToolArguments(args),
	})
	out, err := decideTool{}.call(context.Background(), rawParams)
	if err != nil {
		t.Fatal(err)
	}
	resp := decodeText(t, out)
	if resp.ActionKey != "ak-9" || resp.Revision != "rev-9" || resp.PolicyVersion != "pv-9" {
		t.Fatalf("correlation should be echoed from partial args: %+v", resp)
	}
	if resp.Reason != policy.ReasonBadRequestFallback {
		t.Fatalf("want bad_request fallback, got %+v", resp)
	}
}

// TestMCPConfirmedStallAlwaysKeeps is the direct MCP assertion for batch 8:
// even with complete trigger/failure identity, a whitelisted next tier and
// stall_confirmed=true, the tool must return a keep JSON text with no route.
func TestMCPConfirmedStallAlwaysKeeps(t *testing.T) {
	args := map[string]any{
		"schema_version":  1,
		"action_key":      "k-stall",
		"revision":        "r-stall",
		"policy_version":  "p",
		"phase":           "execution",
		"task_type":       "diagnose",
		"signal":          "stalled",
		"allowed_routes":  []string{"seed", "neon_high"},
		"current_route":   "seed",
		"locked":          false,
		"stall_confirmed": true,
		"trigger_id":      "event-9",
		"failure_id":      "defect-9",
	}
	result := callDecide(t, args)
	resp := decodeText(t, result)
	if resp.Action != policy.ActionKeep || resp.Route != "" {
		t.Fatalf("confirmed actionable stall must be keep with empty route, got %+v", resp)
	}
	if resp.Reason != policy.ReasonStalledObservationOnly {
		t.Fatalf("reason = %s, want %s", resp.Reason, policy.ReasonStalledObservationOnly)
	}
}

// TestMCPQualityRulesUnchangedByStallLockdown is the quality invariant through
// the actual MCP entry: 1 retry, 2 handoff to the next route, missing count
// keeps; stall lockdown must not alter these.
func TestMCPQualityRulesUnchangedByStallLockdown(t *testing.T) {
	allowed := []string{"seed", "sol_max"}

	one := callDecide(t, map[string]any{
		"schema_version": 1, "action_key": "k1", "phase": "execution",
		"task_type": "development", "signal": "quality", "allowed_routes": allowed,
		"current_route": "seed", "quality_failures": 1,
		"trigger_id": "e1", "failure_id": "f1",
	})
	if r := decodeText(t, one); r.Action != policy.ActionRetry || r.Route != "" {
		t.Fatalf("quality 1 = %+v", r)
	}

	two := callDecide(t, map[string]any{
		"schema_version": 1, "action_key": "k2", "phase": "execution",
		"task_type": "development", "signal": "quality", "allowed_routes": allowed,
		"current_route": "seed", "quality_failures": 2,
		"trigger_id": "e2", "failure_id": "f2",
	})
	if r := decodeText(t, two); r.Action != policy.ActionHandoff || r.Route != policy.RouteSolMax {
		t.Fatalf("quality 2 = %+v", r)
	}

	missing := callDecide(t, map[string]any{
		"schema_version": 1, "action_key": "k3", "phase": "execution",
		"task_type": "development", "signal": "quality", "allowed_routes": allowed,
		"current_route": "seed",
		"trigger_id":    "e3", "failure_id": "f3",
	})
	if r := decodeText(t, missing); r.Action != policy.ActionKeep || r.Reason != policy.ReasonQualityCountMissing {
		t.Fatalf("quality missing = %+v", r)
	}
}

// TestMCPQualityEmptyWhitelistFailsClosed is the direct MCP assertion for
// review P1: a second quality failure with an omitted allowed_routes must not
// emit a handoff to sol_max. The contract's first-failure retry changes no
// route and must still succeed with an empty/omitted whitelist.
func TestMCPQualityEmptyWhitelistFailsClosed(t *testing.T) {
	for _, allowed := range []any{nil, []string{}} {
		args := map[string]any{
			"schema_version": 1, "action_key": "k-empty-wl-two", "phase": "execution",
			"task_type": "development", "signal": "quality",
			"current_route": "seed", "quality_failures": 2,
			"trigger_id": "e1", "failure_id": "f1",
		}
		if allowed != nil {
			args["allowed_routes"] = allowed
		}
		resp := decodeText(t, callDecide(t, args))
		if resp.Action != policy.ActionKeep || resp.Route != "" || resp.Reason != policy.ReasonNoAllowedRoutes {
			t.Fatalf("empty/omitted whitelist must fail closed at handoff, got %+v", resp)
		}

		one := map[string]any{
			"schema_version": 1, "action_key": "k-empty-wl-one", "phase": "execution",
			"task_type": "development", "signal": "quality",
			"current_route": "seed", "quality_failures": 1,
			"trigger_id": "e1", "failure_id": "f1",
		}
		if allowed != nil {
			one["allowed_routes"] = allowed
		}
		if r := decodeText(t, callDecide(t, one)); r.Action != policy.ActionRetry || r.Route != "" || r.Reason != policy.ReasonQualityRetryFirst {
			t.Fatalf("first retry must not be whitelist-gated, got %+v", r)
		}
	}
}

// TestMCPInvalidTaskTypeBlocksQualityActions is the direct MCP assertion for
// review P2: an unrecognized task_type must not become a retry on failure 1
// or a handoff on failure 2.
func TestMCPInvalidTaskTypeBlocksQualityActions(t *testing.T) {
	one := callDecide(t, map[string]any{
		"schema_version": 1, "action_key": "k-bad-type-1", "phase": "execution",
		"task_type": "super-architecture-x", "signal": "quality",
		"allowed_routes": []string{"seed", "sol_max"}, "current_route": "seed",
		"quality_failures": 1, "trigger_id": "e1", "failure_id": "f1",
	})
	if r := decodeText(t, one); r.Action != policy.ActionKeep || r.Reason != policy.ReasonInvalidTaskType {
		t.Fatalf("invalid type failure 1 = %+v", r)
	}

	two := callDecide(t, map[string]any{
		"schema_version": 1, "action_key": "k-bad-type-2", "phase": "execution",
		"task_type": "super-architecture-x", "signal": "quality",
		"allowed_routes": []string{"seed", "sol_max"}, "current_route": "seed",
		"quality_failures": 2, "trigger_id": "e2", "failure_id": "f2",
	})
	if r := decodeText(t, two); r.Action != policy.ActionKeep || r.Reason != policy.ReasonInvalidTaskType {
		t.Fatalf("invalid type failure 2 = %+v", r)
	}
}

// TestExttestMCPConformance runs the SDK's own protocol conformance against the
// packaged manifest: every declared read tool must answer mcp_tools.call.
func TestExttestMCPConformance(t *testing.T) {
	exttest.CheckMCPTools(t, manifest, exttest.Serve(t, program()))
}

func decodeText(t *testing.T, out any) policy.Response {
	t.Helper()
	result, ok := out.(wire.MCPToolCallResult)
	if !ok {
		t.Fatalf("result type %T", out)
	}
	var resp policy.Response
	if err := json.Unmarshal([]byte(result.Text), &resp); err != nil {
		t.Fatalf("decode %q: %v", result.Text, err)
	}
	return resp
}

func asExtError(err error, target **ext.Error) bool {
	for err != nil {
		if e, ok := err.(*ext.Error); ok {
			*target = e
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
