package modelpool

import "encoding/json"

// Typed JSON-RPC 2.0 envelopes and Antigravity ACP payloads for the warm worker
// engine. The archguard keeps agentexec execution payloads typed; these structs
// reproduce exactly the wire shape the node engine previously assembled with
// untyped maps. Field order is irrelevant to JSON-RPC peers.

// rpcEnvelope is a client->server JSON-RPC request. Notifications leave ID zero,
// which omits the id member.
type rpcEnvelope struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// rpcReply is a server->client JSON-RPC response/request reply. The request id is
// opaque (number or string), so it is carried as raw JSON.
type rpcReply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcReplyError  `json:"error,omitempty"`
}

type rpcReplyError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type acpSessionIDParams struct {
	SessionID string `json:"sessionId"`
}

type acpNewSessionMeta struct {
	Antigravity acpAntigravityMeta `json:"antigravity"`
}

type acpAntigravityMeta struct {
	SystemPrompt acpSystemPromptMeta `json:"systemPrompt"`
}

type acpSystemPromptMeta struct {
	Append string `json:"append"`
}

type acpNewSessionParams struct {
	CWD        string             `json:"cwd"`
	MCPServers []any              `json:"mcpServers"`
	Meta       *acpNewSessionMeta `json:"_meta,omitempty"`
}

type acpSetModelParams struct {
	SessionID string `json:"sessionId"`
	ModelID   string `json:"modelId"`
}

type acpSetConfigOptionParams struct {
	SessionID string `json:"sessionId"`
	ConfigID  string `json:"configId"`
	Value     string `json:"value"`
}

type acpPromptPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type acpPromptParams struct {
	SessionID string          `json:"sessionId"`
	Prompt    []acpPromptPart `json:"prompt"`
}

type acpPermissionOutcome struct {
	Outcome string `json:"outcome"`
}

type acpPermissionResult struct {
	Outcome acpPermissionOutcome `json:"outcome"`
}

type acpActionResult struct {
	Action string `json:"action"`
}

// warmInitializeResult is the subset of the `initialize` result the warm worker
// guardrails inspect: the native per-session systemPrompt.append capability and
// the offered authentication methods.
type warmInitializeResult struct {
	AgentCapabilities struct {
		Meta struct {
			Antigravity struct {
				SystemPrompt struct {
					Append bool `json:"append"`
				} `json:"systemPrompt"`
			} `json:"antigravity"`
		} `json:"_meta"`
	} `json:"agentCapabilities"`
	AuthMethods []struct {
		ID string `json:"id"`
	} `json:"authMethods"`
}

// ParseWarmInitialize decodes an `initialize` result and reports whether the
// native systemPrompt.append capability is present together with the offered
// authentication method ids.
func ParseWarmInitialize(raw []byte) (appendCapable bool, authMethodIDs []string, err error) {
	var res warmInitializeResult
	if err = json.Unmarshal(raw, &res); err != nil {
		return false, nil, err
	}
	ids := make([]string, 0, len(res.AuthMethods))
	for _, method := range res.AuthMethods {
		ids = append(ids, method.ID)
	}
	return res.AgentCapabilities.Meta.Antigravity.SystemPrompt.Append, ids, nil
}
