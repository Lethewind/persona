package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/secgate/secrets"
	"github.com/nwverse/persona/server/internal/proto"
)

// bashGate gives hooks.DecideBash this node's sessions and rules. It decides nothing itself, the order least of all.
type bashGate struct{ n *Node }

func (g bashGate) AwaitLoaded(ctx context.Context) error { return g.n.awaitStateLoaded(ctx) }
func (g bashGate) IsAssistant(in hookInput) bool         { return g.n.isAssistantSession(string(in.SessionID)) }
func (g bashGate) IsGuest(in hookInput) bool {
	guest, _, _, _, _ := g.n.guests(nil).Resolve(string(in.SessionID), in.Cwd)
	return guest
}

// ComputerUse checks the command's cua-driver calls the way the driver's own tools are (cua_gate.go).
func (g bashGate) ComputerUse(ctx context.Context, in hookInput, command string) string {
	why := cuaBashVerdict(ctx, command)
	if why != "" {
		g.n.logf("refused a cua-driver call in Bash for %s: protected app, or not checked", in.SessionID)
	}
	return why
}

// OnePassword checks its own 1Password CLI calls (secrets/op_gate.go, #17679), unless the owner turned the guard off (#25340).
func (g bashGate) OnePassword(in hookInput, command string) string {
	why := secrets.OpRefusalOn(g.n.dir, command)
	if why != "" {
		g.n.logf("refused a direct op call in Bash for %s: 1Password authorizes per process chain", in.SessionID)
	}
	return why
}

// Taint goes by the hook's permission mode; the assistant's check goes by the session's (larkCheckOutcomeWithMode).
func (g bashGate) Taint(ctx context.Context, in hookInput, command string, ix proto.Interaction) (hooks.Decision, error) {
	out, _, err := g.n.taintPivotOutcome(ctx, string(in.SessionID), in.Cwd, command, in.PermissionMode, ix)
	return hooks.ParseDecision(out.decision, out.reason), err
}
func (g bashGate) DocumentRedirect(ctx context.Context, in hookInput, command string) (string, bool) {
	return g.n.docWriteRedirect(ctx, string(in.SessionID), in.Cwd, command, "")
}
func (g bashGate) WriteBoundary(ctx context.Context, in hookInput, ix proto.Interaction) (hooks.Decision, error) {
	return g.n.hookWriteBoundary(ctx, in, ix, json.RawMessage(in.ToolInput))
}
func (g bashGate) AssistantBash(ctx context.Context, in hookInput, ix proto.Interaction) (hooks.Decision, error) {
	return g.n.larkGateWithEdit(ctx, in, ix)
}

// preToolOutput alone puts a hooks.Decision on the wire, its error as it came. A call left to the CLI has a nil output.
func preToolOutput(d hooks.Decision, err error) (any, error) {
	var p preToolPrinter
	d.Accept(&p)
	return p.out, err
}

type preToolPrinter struct{ out any }

func (p *preToolPrinter) VisitDeny(reason string) { p.out = preToolDecision("deny", reason) }
func (p *preToolPrinter) VisitAllow(reason string, updatedInput json.RawMessage) {
	p.out = preToolDecision("allow", reason)
	if updatedInput != nil {
		p.out.(map[string]any)["hookSpecificOutput"].(map[string]any)["updatedInput"] = updatedInput
	}
}

func preToolDecision(decision, reason string) any {
	return map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse", "permissionDecision": decision, "permissionDecisionReason": reason,
	}}
}
