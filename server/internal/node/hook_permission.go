package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// permissionGate gives hooks.DecidePermission this node's sessions, rules and cards. It decides nothing itself, the
// order least of all.
type permissionGate struct {
	bashGate // the session's state, assistant and guest
	req      sockRequest
}

func (g permissionGate) IsInbox(in hookInput) bool {
	return g.n.assistantOrigin(string(in.SessionID)) == originInbox
}
func (g permissionGate) IsVisitor(in hookInput) bool {
	return g.n.sessionFlags().Visitor(string(in.SessionID)) || g.n.sessionFlags().Router(string(in.SessionID))
}
func (g permissionGate) IsReadOnly(in hookInput) bool {
	return g.n.isDispatchReadonly(string(in.SessionID))
}
func (g permissionGate) TaintEnforced(in hookInput) bool {
	return g.n.taintEnforcesSession(string(in.SessionID))
}

// Card shows a folded call (#23568) as the tool it carries: a folded meta-call arrives as persona_tool_call (or the
// historical persona_call alias) with an {name, arguments} envelope, and the card's title, summary and risk
// classification are the real inner tool's, so the user sees the actual action.
func (g permissionGate) Card(ctx context.Context, in hookInput, ix proto.Interaction) (proto.Interaction, string, bool) {
	n, sid, input := g.n, string(in.SessionID), json.RawMessage(in.ToolInput)
	folded := compat.IsFoldMetaTool(in.ToolName)
	inner, args, ok := compat.FoldInnerCall(in.ToolName, input)
	ix.Kind, ix.Summary = proto.IxPermission, toolSummary(in.ToolName, input)
	ix.LoopPathsVerified, ix.ReadPathsVerified, ix.ExternalReadVerified = secgate.ReadPathsWithDispatch(in.ToolName, input, in.Cwd, ix.Cwd, n.isDispatchReadonly(sid), n.dispatchReadonlyClassifier(ctx, sid, nil))
	ix.WorkspaceWriteVerified = !folded && !n.isDispatchReadonly(sid) && ix.Cwd == in.Cwd && secgate.WorkspaceWrite(in.PermissionMode, in.ToolName, input, in.Cwd)
	if ok {
		ix.ToolName, ix.ToolInput, ix.Summary = compat.FoldCanonicalName(in.ToolName, input), args, toolSummary(inner, args)
	}
	return ix, inner, folded
}
func (g permissionGate) SharedMemory(in hookInput) string {
	_, cwd := g.n.assistantOriginCwd(string(in.SessionID))
	if !g.n.isInboxSharedMemoryWrite(in.ToolName, json.RawMessage(in.ToolInput), firstNonEmpty(in.Cwd, cwd), cwd) {
		return ""
	}
	g.n.logf("assistant %s: %s to shared auto-memory denied in Inbox conversation", short(string(in.SessionID)), in.ToolName)
	return inboxMemoryWriteRefusal
}
func (g permissionGate) OwnWorkspace(in hookInput) bool { return g.n.ownWorkspaceCall(in) }
func (g permissionGate) OutsideRead(in hookInput) bool  { return g.n.readOutsideCall(in) }
func (g permissionGate) DocumentPreview(ctx context.Context, in hookInput) bool {
	return larkgateport.IsReadOnlyPrepareMCPTool(in.ToolName, json.RawMessage(in.ToolInput)) && g.n.docPreparePermAllowed(ctx, string(in.SessionID), in.Cwd)
}

// The grants are the node's own session × name table (nodekit.FoldGrantTable).
func (g permissionGate) FoldGranted(in hookInput, inner string) bool {
	granted := g.n.foldGrants.Allow(string(in.SessionID), inner)
	if granted {
		g.n.logf("fold grant allows %s through %s in session %s", inner, in.ToolName, short(string(in.SessionID)))
	}
	return granted
}
func (g permissionGate) GrantFold(in hookInput, inner string) {
	g.n.foldGrants.Grant(string(in.SessionID), inner)
	g.n.logf("fold always-grant %s for session %s", inner, short(string(in.SessionID)))
}
func (g permissionGate) ClearFoldGrants(in hookInput) {
	g.n.foldGrants.ClearSession(string(in.SessionID))
}
func (g permissionGate) Ask(ctx context.Context, card proto.Interaction) (proto.Resolution, bool, error) {
	return g.n.ask(ctx, card)
}
func (g permissionGate) FollowApproval(in hookInput) {
	g.n.watchAllow(string(in.SessionID), g.n.allowPane(g.req, string(in.SessionID)))
}
func (g permissionGate) LeavePlanMode(in hookInput) {
	g.n.state.ClearPlanSelfEntered(string(in.SessionID))
}
func (g permissionGate) SaveReceipt(in hookInput, card proto.Interaction, res proto.Resolution) {
	g.n.receipts.Save(card, res, hooks.PermissionScope(in), hooks.PermissionKey(in))
}
