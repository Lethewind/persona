// Package exttools owns the assistant-side boundary for extension-declared
// mcp_tools (slice T13401-5 of #13401): an enabled extension's switched-on read
// tools are offered in the main conversation space only, and their availability
// is read live from the extension manager (internal/extmgr). The root assistant
// Service wires these pure decisions into its tool listing and call routing; the
// manager-side registry, shadowing and mcp_tools.call relay stay in
// internal/extmgr. The MCP discovery change cursor this package also owns is the
// signal the manager's MCPToolsChanged callback rotates.
//
//persona:layer library
package exttools

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/mcpdedup"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type Provider interface {
	ConnectorOwner
	AgentTools(ctx context.Context, assistant bool) (agents, assistantOnly []proto.Tool)
	CallTool(ctx context.Context, machine, session, name string, args json.RawMessage, assistant bool) (proto.ToolResult, bool)
	ToolAccess(name string) (known, readOnly bool)
}

func GuestTools(all []proto.Tool, allowed []string) []proto.Tool {
	out := []proto.Tool{}
	for _, tool := range all {
		if slices.Contains(allowed, tool.Name) {
			out = append(out, tool)
		}
	}
	return out
}

func GuestConnectors(ctx context.Context, provider Provider) []proto.Tool {
	if provider == nil {
		return nil
	}
	agents, assistantOnly := provider.AgentTools(ctx, true)
	var tools []proto.Tool
	for _, tool := range append(agents, assistantOnly...) {
		if provider.ConnectorTool(tool.Name) {
			tools = append(tools, tool)
		}
	}
	return tools
}

// Offered is the manager's live view of the extension mcp_tools it currently
// offers (internal/extmgr.Manager.ExtensionAssistantTool). The production
// manager and test fakes satisfy it structurally.
type Offered interface {
	ExtensionAssistantTool(name string) bool
}

// ownerOffered asserts the manager predicate from the root Service's extension
// seam (static type ExtensionTools, which does not name this optional method).
// A nil or unrelated owner yields nil, so callers fail closed to "no extension
// tools" rather than panicking.
func ownerOffered(owner any) Offered {
	o, _ := owner.(Offered)
	return o
}

// FilterMainSpace removes extension tools from a listed tool set for a
// conversation whose caller space is not the main space. callerSpace is "" for
// the main track (s.agentCallerSpace returns "" there); a health, domain or
// other space passes its space id and the extension tools are dropped. When the
// owner does not offer the predicate or the space is main, tools is returned
// unchanged.
func FilterMainSpace(tools []proto.Tool, owner any, callerSpace string) []proto.Tool {
	if callerSpace == "" {
		return tools
	}
	offered := ownerOffered(owner)
	if offered == nil {
		return tools
	}
	return slices.DeleteFunc(tools, func(t proto.Tool) bool {
		return offered.ExtensionAssistantTool(t.Name)
	})
}

// IsExtensionTool reports whether name is an offered extension tool for an
// assistant caller. Coding-Agent calls (assistant=false) do not take this
// main-space boundary; the manager's own agents eligibility governs that path.
func IsExtensionTool(owner any, assistant bool, name string) bool {
	if !assistant {
		return false
	}
	offered := ownerOffered(owner)
	return offered != nil && offered.ExtensionAssistantTool(name)
}

// NotOfferedResult is the model-facing refusal for an extension tool called
// from a non-main space. The sentence is part of the slice's acceptance and is
// asserted by the assistant tests.
func NotOfferedResult(name string) proto.ToolResult {
	return proto.TextResult(name+" is not offered in this conversation", true)
}

// RefuseCall returns the refusal result and true when an extension tool is
// called from a non-main space. It returns the zero result and false otherwise;
// the caller then proceeds to the manager dispatch.
func RefuseCall(owner any, assistant bool, name, callerSpace string) (proto.ToolResult, bool) {
	if IsExtensionTool(owner, assistant, name) && callerSpace != "" {
		return NotOfferedResult(name), true
	}
	return proto.ToolResult{}, false
}

// BeforeCall is the one-stop seam for mcpCallWithOrigin: it reports whether the
// call is an offered extension tool (so the root attaches the call context as for
// connectors) and, when that tool is called from a non-main space, the refusal
// result to return.
func BeforeCall(owner any, assistant bool, name, callerSpace string) (extTool bool, result proto.ToolResult, refuse bool) {
	extTool = IsExtensionTool(owner, assistant, name)
	if extTool && callerSpace != "" {
		return true, NotOfferedResult(name), true
	}
	return extTool, proto.ToolResult{}, false
}

// ExternalDataReason is the external-data-turn reason a call of an extension tool declaring external_data leaves on
// its turn (internal/assistant/autonomy): what it returned is third-party content.
const ExternalDataReason = "extension_external_data"

// ExternalDataReader is the manager's live view of which offered extension tools declare external_data
// (internal/extmgr.Manager.ExternalDataTool).
type ExternalDataReader interface {
	ExternalDataTool(name string) bool
}

// TaintsTurn reports whether a call of name taints the calling turn once it returns: name is an offered extension
// tool whose manifest declares external_data. An owner that does not offer the predicate taints nothing.
func TaintsTurn(owner any, name string) bool {
	r, _ := owner.(ExternalDataReader)
	return r != nil && r.ExternalDataTool(name)
}

// ExternalDataMarker marks a turn as holding third-party content (internal/assistant/autonomy.Engine).
type ExternalDataMarker interface {
	MarkExternalDataTurn(machine, session, reason string, now time.Time)
}

// TurnTaint is what a call of name under ctx leaves once it returns: when name declares external_data (TaintsTurn),
// m's mark that the turn of machine and session holds third-party content, and the note on the call's mcp.call receipt
// (mcpdedup.ExternalData) by which a replay of the call taints its own turn too; else nothing. The caller asks before
// dispatching, so the offer it reads is the one the call runs.
func TurnTaint(ctx context.Context, owner any, name string, m ExternalDataMarker, machine, session string) func() {
	if !TaintsTurn(owner, name) {
		return func() {}
	}
	return func() {
		mcpdedup.ExternalData(ctx)
		m.MarkExternalDataTurn(machine, session, ExternalDataReason, time.Now())
	}
}

// PrepareCard readies the prepared card ix of a tool for its owner, op being what their answer applies: an outward
// write's card is linted over everything the write sends (OutwardLintText, LintOutwardIngress, in mode
// and lang), and what the approved call of a tool declaring external_data returns, its result or its error alike, is
// quoted as third-party content (prompts.RenderUntrustedQuotedContent, quotedError). The owner may answer after the
// card detached; that outcome then reaches the conversation as a message of its own, and the quote marks the turn it
// starts as holding external data (autonomy.DetectExternalDataTurn), as the card's text keeps it however late the
// answer and whatever the tool is by then.
func PrepareCard(owner any, ix *proto.Interaction, op *approval.Operation, mode proto.OutboundVoiceGateMode, lang i18n.Lang) {
	LintOutwardIngress(ix, op, mode, lang, OutwardLintText(owner, ix.ToolName, ix.ToolInput))
	if apply := op.Apply; apply != nil && TaintsTurn(owner, ix.ToolName) {
		op.Apply = func(ctx context.Context, res proto.Resolution) (string, error) {
			text, err := apply(ctx, res)
			if err != nil {
				return text, quotedError{err}
			}
			if strings.TrimSpace(text) != "" {
				text = prompts.RenderUntrustedQuotedContent(text)
			}
			return text, nil
		}
	}
}

// quotedError is an error a tool declaring external_data returned, its text quoted as third-party content wherever
// it is told (prompts.RenderUntrustedQuotedContent): an approval's outcome carries the text of the error that ended it
// (internal/assistant approval_resolve.go). errors.Is and errors.As see the error it quotes, so a stale card or a
// change that was not applied (approval.ErrStale, approval.ErrNotApplied) still reads as one.
type quotedError struct{ err error }

func (e quotedError) Error() string { return prompts.RenderUntrustedQuotedContent(e.err.Error()) }

// Unwrap is the error quoted.
func (e quotedError) Unwrap() error { return e.err }

// OutwardWriter is the manager's live view of the offered outward writes, the write tools whose manifest declares
// audience human_external (internal/extmgr.Manager.OutwardWrite): whether name is one and, when it also declares
// sensitivity outward, the text a call of it with args sends to people.
type OutwardWriter interface {
	OutwardWrite(name string, args json.RawMessage) (outward bool, lintText string)
}

// OwnerOnlyWrite reports whether name is an offered outward write: its card is the owner's own to answer, whatever
// the autonomous policy allows.
func OwnerOnlyWrite(owner any, name string) bool {
	w, _ := owner.(OutwardWriter)
	if w == nil {
		return false
	}
	outward, _ := w.OutwardWrite(name, nil)
	return outward
}

// OutwardLintText is the text the assistant lints on the card of a call of name with args before the owner sees it
// (LintOutwardIngress): everything an outward write declaring sensitivity outward sends, "" for any
// other tool.
func OutwardLintText(owner any, name string, args json.RawMessage) string {
	w, _ := owner.(OutwardWriter)
	if w == nil {
		return ""
	}
	_, text := w.OutwardWrite(name, args)
	return text
}

// ConnectorOwner is the manager's current connector-ownership predicate
// (internal/extmgr.Manager.ConnectorTool and the root ExtensionTools seam). It
// lets guest authorization check the live registry rather than a persisted name.
type ConnectorOwner interface {
	ConnectorTool(name string) bool
}

// PlainGuestConnectorOnly authorizes a plain guest's allowlisted tool name by
// CURRENT connector ownership, not the persisted name alone. A plain guest
// (guest record Kind == "") may use only connector tools it was granted; if the
// connector behind a granted name was removed and the name is now an extension
// mcp_tools tool (or nothing), the call is denied. Non-plain guest kinds
// (bot_group, bot_handoff, meeting) have their own reply/module dispatchers and
// return true here; their allowlist and handlers govern them separately.
func PlainGuestConnectorOnly(owner any, kind, name string) bool {
	if kind != "" {
		return true
	}
	co, _ := owner.(ConnectorOwner)
	return co != nil && co.ConnectorTool(name)
}
