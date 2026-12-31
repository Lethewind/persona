package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// WriteBoundaryReason identifies a refusal even when the client locale changes.
const WriteBoundaryReason = "write_boundary"

type RuntimeMainConversationKey struct{}

// Writes binds a write check to the same policy and memory owners used at
// launch. The policy is fetched only for conversations in scope.
type Writes struct {
	bin, dir, home string
	memoryDir      func(string) string
	policy         *execpolicy.PolicyStore
	snapshot       func(context.Context) execpolicy.Snapshot
}

func NewWrites(bin, dir, home string, memoryDir func(string) string, policy *execpolicy.PolicyStore, snapshot func(context.Context) execpolicy.Snapshot) Writes {
	return Writes{bin, dir, home, memoryDir, policy, snapshot}
}

// MainWriteSession excludes Inbox, guest, retired and remote conversations even if their
// parent was once marked as the main conversation.
func MainWriteSession(st record.View, id string, remote func(string) bool) bool {
	return st.IsMain() && st.Origin() != modelswitch.OriginInbox && st.Guest() == nil && !st.SegmentRetired() && !remote(id)
}

func (n Writes) Roots(cfg proto.AssistantWriteBoundary, cwd string) []string {
	roots := append([]string{assistantguest.AssistantDirOf(n.dir, n.home, ".persona/assistant")}, cfg.WritableRoots...)
	if cwd != "" {
		roots = append(roots, n.memoryDir(cwd), filepath.Join(cwd, "memory"))
	}
	return roots
}

func (n Writes) CodexApplies(ctx context.Context, launched proto.AssistantWriteBoundary) bool {
	cfg, _, known := n.snapshot(ctx).Boundary()
	return !cfg.IsZero() || (!known && !launched.IsZero())
}

func (n Writes) ProcessKey(p *Process, convCwd string) string {
	started := p.StartedWith() // the caller's roots are a list of its own
	policy := started.WritePolicy
	return writeboundary.ConfinementKey(n.home, !policy.IsZero(), policy.OSSandbox, n.Roots(policy, cmp.Or(started.Cwd, convCwd)))
}

// Check compares the running sandbox with the current roots. The protected
// hook can vouch for a missing record but never confer a write grant.
func (n Writes) Check(ctx context.Context, main bool, convCwd, cwd, tool string, raw json.RawMessage, explicitPaths []string, confinement func() string) writeboundary.Decision {
	protected := hooks.ProtectedOrVouched(ctx)
	if !main && !protected {
		return writeboundary.Decision{}
	}
	return n.snapshot(ctx).CheckWithOSConfinement(protected, !main, confinement(), n.home, func(b proto.AssistantWriteBoundary) []string {
		return n.Roots(b, convCwd)
	}, UnknownPolicyReason(ctx), func(b writeboundary.Boundary) writeboundary.Decision {
		if explicitPaths != nil {
			return b.CheckPaths(cwd, explicitPaths)
		}
		return b.CheckTool(tool, cwd, raw)
	})
}

func HookWriteDecision(mode string, d writeboundary.Decision, res proto.Resolution, handled bool, err error) (hooks.Decision, error) {
	if handled || err != nil {
		if res.Allow != nil && *res.Allow && mode != proto.ModePlan {
			return hooks.Allow(""), nil
		}
		return hooks.Deny(res.Message), err
	}
	if d.Action() == writeboundary.Allow && mode != proto.ModePlan {
		return hooks.Allow(""), nil
	}
	return hooks.Decision{}, nil
}

// WriteAction is empty when the normal permission checks should continue.
func WriteAction(decision writeboundary.Decision) string {
	switch decision.Action() {
	case writeboundary.Confirm:
		return "confirm"
	case writeboundary.Deny:
		return "deny"
	}
	return ""
}

// ResolveWrite answers a refusal or asks for a one-time confirmation. A
// continuation or a read-only session can never request an exception.
func ResolveWrite(ctx context.Context, ix proto.Interaction, decision writeboundary.Decision, mode string, ask func(context.Context, proto.Interaction) (proto.Resolution, bool, error)) (proto.Resolution, bool, error) {
	refused := proto.Resolution{Allow: proto.Bool(false), Reason: WriteBoundaryReason, Message: decision.Reason()}
	if decision.Action() == writeboundary.Deny || ix.ContinueApprovalID != "" || mode == proto.ModePlan {
		return refused, true, nil
	}
	ix.Kind, ix.Summary = proto.IxPermission, i18n.T(i18n.From(ctx), "node-write-boundary.confirm")
	ix.AlwaysKeys, ix.AlwaysLabel, ix.EditableText, ix.WriteOperation = nil, "", "", true
	if resp, ok, err := ask(ctx, ix); err != nil || !ok || resp.Allow == nil || !*resp.Allow {
		return refused, true, err
	}
	return proto.Resolution{Allow: proto.Bool(true)}, true, nil
}

func launchProtected(execution modelswitch.Execution) bool {
	return execution.IsMain && execution.Origin != modelswitch.OriginInbox
}

func (n Writes) LaunchPolicy(ctx context.Context, execution modelswitch.Execution) proto.AssistantWriteBoundary {
	policy, _, _ := n.CurrentLaunch(ctx, execution)
	return policy
}

func (n Writes) CurrentLaunch(ctx context.Context, execution modelswitch.Execution) (policy proto.AssistantWriteBoundary, known, current bool) {
	if !launchProtected(execution) {
		return proto.AssistantWriteBoundary{}, true, true
	}
	return n.snapshot(ctx).LaunchPolicy()
}

func (n Writes) Launch(ctx context.Context, id string, execution modelswitch.Execution) proto.AssistantWriteBoundary {
	if !launchProtected(execution) {
		return proto.AssistantWriteBoundary{}
	}
	n.snapshot(ctx)
	return n.policy.Launch(id)
}

func (n Writes) Forget(id string, records execpolicy.Records) {
	n.policy.Forget(id)
	records.Note(id, proto.AssistantWriteBoundary{})
}

func UnknownPolicyReason(ctx context.Context) string {
	return i18n.T(i18n.From(ctx), "node-write-boundary.policy_unknown")
}
