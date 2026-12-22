package main

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona-extensions/extensions/dispatch-policy/policy"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// ToolName is the unique read-only MCP tool id fixed by contract batch 6.
// The extension id is dispatch-policy, whose hub prefix is dispatchpolicy_.
// The logical method name dispatch.decide is the hub adapter's binding; the
// MCP contribution name stays dispatchpolicy_decide. There is no alias.
const ToolName = "dispatchpolicy_decide"

// maxRequestBytes bounds a single decision request. Snapshots are small
// structured objects; anything larger is a malformed hub request and falls
// back to keep rather than being parsed unbounded.
const maxRequestBytes = 1 << 20

// decideTool implements mcp_tools.call for the single read-only decision tool.
// It never returns a routing-changing error: every failure mode is encoded as
// a keep proposal (or a coded error only for protocol-level misuse such as an
// unknown contribution). The hub treats keep exactly like its original path.
type decideTool struct{}

func (decideTool) call(ctx context.Context, raw json.RawMessage) (any, error) {
	var params wire.MCPToolCallParams
	if err := json.Unmarshal(raw, &params); err != nil {
		// A corrupt envelope cannot name a contribution; answer a keep proposal
		// rather than a routing-changing result. The hub falls back to its path.
		return keepText(policy.Keep(policy.Request{}, policy.ReasonBadRequestFallback)), nil
	}
	if params.Contribution != ToolName {
		return nil, &ext.Error{Code: wire.ErrorCodeNoContribution, Message: "unknown dispatch policy tool"}
	}
	if len(params.Args) > maxRequestBytes {
		return keepText(policy.Keep(policy.Request{}, policy.ReasonBadRequestFallback)), nil
	}

	req, err := decodeRequest(params.Args)
	if err != nil {
		// Preserve correlation fields when the envelope is partially readable.
		var echo struct {
			ActionKey     string `json:"action_key"`
			Revision      string `json:"revision"`
			PolicyVersion string `json:"policy_version"`
		}
		_ = json.Unmarshal(params.Args, &echo)
		fallback := policy.Keep(policy.Request{
			ActionKey:     echo.ActionKey,
			Revision:      echo.Revision,
			PolicyVersion: echo.PolicyVersion,
		}, policy.ReasonBadRequestFallback)
		return keepText(fallback), nil
	}

	resp := decideSafe(ctx, req)
	return keepText(resp), nil
}

// decodeRequest parses the contract request. Unknown fields are ignored on
// purpose: later contract batches add fields, and an older plugin build must
// still answer rather than reject the whole dispatch.
func decodeRequest(args wire.MCPToolArguments) (policy.Request, error) {
	var req policy.Request
	if len(args) == 0 {
		// The conformance harness calls with {}; zero values then fail the
		// schema-version check into a keep response.
		return req, nil
	}
	if err := json.Unmarshal(args, &req); err != nil {
		return req, err
	}
	return req, nil
}

// decideSafe applies a panic guard around the pure judgement; cancellation and
// timeout are handled inside policy.DecideContext. Both are part of the
// fallback contract: the hub must receive a keep proposal and continue with its
// original dispatch.
func decideSafe(ctx context.Context, req policy.Request) (out policy.Response) {
	defer func() {
		if r := recover(); r != nil {
			out = policy.Keep(req, policy.ReasonPanicFallback)
			_ = r
		}
	}()
	return policy.DecideContext(ctx, req)
}

func keepText(resp policy.Response) wire.MCPToolCallResult {
	b, err := json.Marshal(resp)
	if err != nil {
		// Response is a flat struct of strings/int; marshalling cannot fail,
		// but stay safe with a minimal keep document.
		b = []byte(fmt.Sprintf(`{"schema_version":1,"action":"keep","reason":%q}`, policy.ReasonPanicFallback))
	}
	return wire.MCPToolCallResult{Text: string(b)}
}
