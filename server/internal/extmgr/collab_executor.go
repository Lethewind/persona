package extmgr

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/collabport"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type collabTransport struct {
	h   *Manager
	eng collabport.Engine
}

func (h *Manager) newCollabTransport() collabport.TurnTransport {
	return collabTransport{h: h, eng: h.collab.engine}
}

// checkTurn reads the current seat and permit, including after the owner has
// answered and again when a busy recipient becomes available. A group never
// acts with the authority of one of its members.
func (t collabTransport) checkTurn(ctx context.Context, req collabwire.TurnDispatchRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if on, err := t.h.collabOn(ctx); err != nil || !on {
		return errCollabOff
	}
	p := req.Permit
	g, err := t.eng.GetGroup(ctx, p.GroupID)
	if err != nil || g.ActiveRunID != p.RunID || g.Epoch != p.Epoch {
		return collabport.ErrStaleTurnPermit
	}
	members, err := t.eng.ListMembers(ctx, p.GroupID)
	if err != nil {
		return err
	}
	for _, m := range members {
		if m.ParticipantID != p.SpeakerID || m.Role == collabwire.GroupMemberRoleObserver ||
			m.Kind == collabwire.ParticipantKindHuman || !reflect.DeepEqual(m, req.Member) {
			continue
		}
		run, err := t.eng.GetRun(ctx, p.RunID)
		if err != nil || run.GroupID != g.ID || run.Epoch != p.Epoch || run.Status != collabwire.GroupRunStatusRunning ||
			run.ActiveTurn == nil || !collabwire.PermitMatches(*run.ActiveTurn, p) {
			break
		}
		if expires := run.ActiveTurn.ExpiresAt; !expires.IsZero() && !time.Now().Before(expires) {
			return context.DeadlineExceeded
		}
		return ctx.Err()
	}
	return collabport.ErrStaleTurnPermit
}

func (t collabTransport) DispatchTurn(ctx context.Context, req collabwire.TurnDispatchRequest) (collabwire.TurnDispatchOutput, error) {
	var empty collabwire.TurnDispatchOutput
	live := func(check context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return t.checkTurn(check, req)
	}
	if err := live(ctx); err != nil {
		return empty, err
	}
	m := req.Member
	send := t.h.opts.DispatchCollabTurn
	target := string(m.Binding.ConversationID)
	switch m.Binding.EndpointKind {
	case collabwire.BindingEndpointKindPersonaConversation:
		if m.Kind != collabwire.ParticipantKindPersonaAgent && m.Kind != collabwire.ParticipantKindLeaderAgent {
			return empty, errCollabValue
		}
	case collabwire.BindingEndpointKindCodingA2a:
		a := m.Binding.AgentRef
		if m.Kind != collabwire.ParticipantKindCodingAgent || a == nil || a.Machine == "" || a.Session == "" {
			return empty, errCollabValue
		}
		target = string(a.Machine) + "/" + string(a.Session)
	default:
		return empty, collabport.ErrUnreachableMember
	}
	if send == nil || strings.TrimSpace(target) == "" || !collabwire.PermitMatches(req.Context.Permit, req.Permit) {
		return empty, collabport.ErrUnreachableMember
	}
	// The interaction is private: its preview contains the exact scoped prompt,
	// and must not be mirrored to a channel or auto-approved by an Agent.
	payload, err := json.Marshal(struct {
		Permit collabwire.TurnPermit         `json:"permit"`
		Target collabwire.ParticipantBinding `json:"target"`
		Text   string                        `json:"text"`
	}{req.Permit, m.Binding, req.Prompt})
	if err != nil {
		return empty, err
	}
	expires, ok := ctx.Deadline()
	if !ok || !time.Now().Before(expires) {
		return empty, context.DeadlineExceeded
	}
	summary := i18n.T(t.h.userLang(), "hub-collab.send", i18n.Args{
		"group": req.Context.GroupName, "member": m.DisplayName, "target": target,
	})
	r, err := t.h.waitInteraction(ctx, proto.Interaction{
		ID: "ix_" + randomHex(12), Kind: proto.IxPermission, ToolName: "collab_send",
		SessionTitle: req.Context.GroupName, Summary: summary, ToolInput: payload,
		MessagePreview: &proto.ApprovalMessagePreview{TargetName: m.DisplayName, TargetID: proto.ApprovalMessageTargetID(target), Body: req.Prompt},
		Private:        true, DecisionClass: proto.DecisionInPerson, OutwardWrite: true,
		CreatedAt: time.Now().UTC(), ExpiresAt: expires.UTC(),
	})
	if err != nil {
		return empty, err
	}
	if r.UserDenied() && !r.Remembered {
		return empty, collabport.ErrDispatchDenied
	}
	if !r.UserAllowed() || r.Remembered || r.Always || r.AlwaysAllow != nil || r.Reason != "" || r.EditedText != "" {
		return empty, errCollabUnavailable
	}
	if err := live(ctx); err != nil {
		return empty, err
	}
	return send(ctx, req, live)
}
