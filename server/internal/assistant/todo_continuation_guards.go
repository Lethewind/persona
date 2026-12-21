package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// sessionUnresolvedApproval reports whether session c has an unresolved approval or owner interaction.
func (s *Service) sessionUnresolvedApproval(c proto.Session) bool {
	return permconfirm.SessionUnresolvedApproval(c, s.pendingInteractions())
}

type todoPredecessorInfo struct {
	agent         TodoAgent
	session       proto.Session
	hasSess       bool
	planLauncher  string
	planModel     string
	tier          string
	planPerm      string
	planReadonly  bool
	boundReadonly bool
}

// todoPredecessor returns the active (or most recently linked) Agent for todo, with its live/decorated
// session snapshot when available, falling back to the to-do's current plan assignment for persisted
// permission/readonly metadata when the live session's permission mode is empty or unavailable (#12980).
func (s *Service) todoPredecessor(ctx context.Context, todo Todo) (todoPredecessorInfo, bool) {
	var picked TodoAgent
	found := false
	for _, a := range todo.Agents {
		if a.active() {
			if !found || !picked.active() || a.LinkedAt.After(picked.LinkedAt) {
				picked, found = a, true
			}
		} else if !found || (!picked.active() && a.LinkedAt.After(picked.LinkedAt)) {
			picked, found = a, true
		}
	}
	if !found {
		return todoPredecessorInfo{}, false
	}
	info := todoPredecessorInfo{agent: picked}
	if c, ok := s.decoratedSession(picked.MachineID, picked.SessionID); ok {
		info.session, info.hasSess = c, true
	} else if c, ok := s.session(ctx, picked.MachineID, picked.SessionID); ok {
		info.session, info.hasSess = c, true
	}
	if r, ok := s.resolvedLaunchFor(ctx, picked.MachineID, picked.SessionID); ok {
		info.planLauncher, info.planModel, info.tier = r.LegacyLauncher, r.EffectiveModel(), r.Preset
		// Enforced read-only Claude uses native "default" while the node
		// enforces the read-only boundary. The exact assignment still matters.
		info.boundReadonly = r.Todo == todo.ID && r.Capability == "readonly"
	}
	info.planReadonly = s.todoStages(ctx)[todo.ID].Readonly || strings.TrimSpace(info.session.PermissionMode) == "plan"
	if info.tier == "" || info.model() == "" || strings.TrimSpace(info.session.PermissionMode) == "" || strings.TrimSpace(info.session.Launcher) == "" || !info.planReadonly {
		if p, idx, err := s.currentPlanAssignment(ctx, todo); err == nil && p != nil && idx >= 0 && idx < len(p.Tasks) {
			pt := p.Tasks[idx]
			info.planLauncher = cmp.Or(info.planLauncher, strings.TrimSpace(pt.Launcher))
			if pt.Resolved != nil {
				info.planModel = cmp.Or(info.planModel, pt.Resolved.EffectiveModel())
				info.tier = cmp.Or(info.tier, pt.Resolved.Preset)
			}
			info.planModel, info.tier = cmp.Or(info.planModel, strings.TrimSpace(pt.Model)), cmp.Or(info.tier, strings.TrimSpace(pt.Tier))
			info.planReadonly = info.planReadonly || pt.Readonly
			if strings.TrimSpace(info.session.PermissionMode) == "" {
				info.planPerm = strings.TrimSpace(cmp.Or(pt.StartPermission, pt.Permission))
				if info.planPerm == "" && info.planReadonly {
					info.planPerm = "plan"
				}
			}
		}
	}
	return info, true
}

func (p todoPredecessorInfo) executionNeedsApproval() bool {
	return p.boundReadonly || p.planReadonly || p.permission() == proto.ModePlan
}

func (p todoPredecessorInfo) model() string {
	return permconfirm.PredecessorModel(p.session, p.planModel)
}

func (p todoPredecessorInfo) launcher() string {
	return permconfirm.PredecessorLauncher(p.hasSess, p.session, p.planLauncher, p.agent.Agent)
}

func (p todoPredecessorInfo) agentKind() string {
	return permconfirm.PredecessorAgentKind(p.hasSess, p.session, p.agent.Agent)
}

func (p todoPredecessorInfo) cwd() string {
	return permconfirm.PredecessorCwd(p.hasSess, p.session, p.agent.Cwd)
}

func (p todoPredecessorInfo) permission() string {
	return permconfirm.PredecessorPermission(p.hasSess, p.session, p.planPerm, p.planReadonly)
}

type continuationSwitch struct {
	machineChanged  bool
	launcherChanged bool
	modelChanged    bool
}

func (c continuationSwitch) any() bool {
	return c.machineChanged || c.launcherChanged || c.modelChanged
}

// continuationSwitchKind classifies machine, launcher, model and role changes for the handoff and permission checks.
func (s *Service) continuationSwitchKind(ctx context.Context, todo Todo, targetMachine, targetLauncher, targetAgent, model, tier string) continuationSwitch {
	pred, ok := s.todoPredecessor(ctx, todo)
	if !ok {
		return continuationSwitch{}
	}
	return s.classifyContinuationSwitch(ctx, pred, targetMachine, s.models().StartLauncher(ctx, strings.TrimSpace(targetLauncher)), targetAgent, model, tier)
}

func (s *Service) classifyContinuationSwitch(ctx context.Context, pred todoPredecessorInfo, machine, launcher, agent, model, tier string) continuationSwitch {
	if !s.collaborationRolesEnabled(ctx) {
		model, tier = "", ""
	}
	return pred.switchTo(machine, launcher, agent, model, tier)
}

func (p todoPredecessorInfo) switchTo(machine, launcher, agent, model, tier string) continuationSwitch {
	return continuationSwitch{
		machineChanged:  machine != "" && p.agent.MachineID != "" && machine != p.agent.MachineID,
		launcherChanged: launcher != p.launcher() || agent != "" && agent != p.agentKind(),
		modelChanged:    model != "" && p.model() != "" && model != p.model() || tier != "" && tier != p.tier,
	}
}

// isProviderSwitchContinuation reports whether continuing todo on (targetMachine, targetLauncher)
// moves work to another launcher, provider, or machine relative to its predecessor.
func (s *Service) isProviderSwitchContinuation(ctx context.Context, todo Todo, targetMachine, targetLauncher string) bool {
	return s.continuationSwitchKind(ctx, todo, targetMachine, targetLauncher, "", "", "").any()
}

// continuationNeedsOwner keeps implicit health detours and non-supervisory continuations behind
// Start. An authorized supervisor may choose another launcher/provider as well as another owned
// machine: handoffLauncherSwitch records that choice, not a new owner-only decision. This predicate
// never grants execution permission; both planning and dispatch enforce checkContinuationBlockers.
func (task PlanTask) continuationNeedsOwner(orchestrates bool) bool {
	return task.HandoffOperationID != "" && (task.Reroute != nil || !orchestrates)
}

// handoffBlockerError carries a machine-readable refusal code for HTTP callers.
type handoffBlockerError struct {
	code string
	msg  string
	err  error
}

func (e handoffBlockerError) Error() string { return e.msg }
func (e handoffBlockerError) Unwrap() error { return e.err }
func (e handoffBlockerError) Text(l i18n.Lang) string {
	if e.err != nil {
		return i18n.Localize(e.err, l)
	}
	return e.msg
}

// checkContinuationBlockers enforces the unresolved-approval, unknown-agent-state,
// and non-escalation invariants before a continuation or provider switch may proceed.
func (s *Service) checkContinuationBlockers(ctx context.Context, todo Todo, targetMachine, targetPermission string, targetReadonly, isProviderSwitch, ownerWritableApproval bool) error {
	for _, a := range todo.Agents {
		if !a.active() {
			continue
		}
		s.todos.mu.RLock()
		other := s.todos.activeBySession[[2]string{a.MachineID, a.SessionID}]
		s.todos.mu.RUnlock()
		if other != "" && other != todo.ID {
			continue
		}
		if agyCompanionIDRe.MatchString(a.SessionID) && s.otherTodoOwnsNamedSession(ctx, a, todo.ID) {
			continue
		}
		var sess proto.Session
		var has bool
		if c, ok := s.decoratedSession(a.MachineID, a.SessionID); ok {
			sess, has = c, true
		} else if c, ok := s.session(ctx, a.MachineID, a.SessionID); ok {
			sess, has = c, true
		}
		liveRow, isStopped, listed, listErr := s.todoAgentStopPresenceRow(ctx, a)
		if listErr != nil {
			return continuesAgentStateUnknownErr("assistant-tools.continues_agent_state_unknown", todo.ID, a.MachineID, a.SessionID, listErr)
		}
		if !has {
			if listed {
				sess, has = liveRow, true
			} else {
				sess = proto.Session{MachineID: a.MachineID, SessionID: a.SessionID}
			}
		}
		if !isStopped && !listed {
			if _, ok := s.device(ctx, a.MachineID); ok {
				if s.probeUnlistedSession(ctx, a.MachineID, a.SessionID, false) != sessionPresenceMissing {
					return continuesAgentStateUnknownErr("assistant-tools.continues_agent_state_unknown", todo.ID, a.MachineID, a.SessionID, nil)
				}
			}
		}
		if s.sessionUnresolvedApproval(sess) || (listed && s.sessionUnresolvedApproval(liveRow)) {
			return handoffBlockerError{
				code: "unresolved_approval",
				msg: fmt.Sprintf("to-do %s has an unresolved approval or question on %s/%s: resolve it directly with the owner first; switching never grants or dismisses approvals",
					todo.ID, a.MachineID, short(a.SessionID)),
			}
		}
	}
	if isProviderSwitch {
		if pred, ok := s.todoPredecessor(ctx, todo); ok {
			return s.checkContinuationPermission(ctx, todo, pred, targetMachine, targetPermission, targetReadonly, ownerWritableApproval)
		}
	}
	return nil
}

func (s *Service) continuationDecision(ctx context.Context, todo Todo, pred todoPredecessorInfo, decisionID string, scopeAt time.Time) (db.TodoDecisionRow, bool) {
	store := s.todoDB()
	if store == nil || decisionID == "" || pred.agent.LinkedAt.IsZero() {
		return db.TodoDecisionRow{}, false
	}
	decisions, err := store.ListTodoDecisions(ctx, todo.ID, false)
	if err != nil {
		return db.TodoDecisionRow{}, false
	}
	return permconfirm.FindContinuationDecision(decisions, todo.ID, decisionID, pred.agent.MachineID, pred.agent.SessionID, askDecisionPrefix, pred.agent.LinkedAt, scopeAt)
}

func (s *Service) continuationExecution(ctx context.Context, todo Todo, pred todoPredecessorInfo) (db.TodoDecisionRow, bool) {
	if !pred.executionNeedsApproval() || pred.agent.LinkedAt.IsZero() {
		return db.TodoDecisionRow{}, false
	}
	brief, ok := s.briefOfTodo(todo.ID)
	if !ok || brief.WorkModeNow != assistantwire.WorkModeExecute {
		return db.TodoDecisionRow{}, false
	}
	for i := len(brief.Log) - 1; i >= 0; i-- {
		event := brief.Log[i]
		if event.Kind != briefEventScope {
			continue
		}
		if event.Todo == todo.ID && event.WorkMode == assistantwire.WorkModeExecute &&
			event.At.After(pred.agent.LinkedAt) && event.ScopeRevision.Equal(brief.scopeRevision()) {
			return s.continuationDecision(ctx, todo, pred, event.DecisionID, event.At)
		}
		break
	}
	return db.TodoDecisionRow{}, false
}

func (s *Service) checkContinuationPermission(ctx context.Context, todo Todo, pred todoPredecessorInfo, machine, permission string, readonly, ownerWritableApproval bool) error {
	grant, grantOK := s.continuationExecution(ctx, todo, pred)
	if permconfirm.ContinuationPermissionAllowed(pred.permission(), permission, pred.planReadonly, readonly, ownerWritableApproval, pred.agent.MachineID, machine, grantOK, grant) {
		return nil
	}
	s.autopull.ObserveGuard(todo.ID, supervisorOf(todo), true)
	return handoffBlockerError{
		code: "permission_escalation",
		msg: fmt.Sprintf("permission_escalation: provider switch cannot raise permissions on to-do %s from %q to %q",
			todo.ID, cmp.Or(pred.permission(), "default"), cmp.Or(strings.TrimSpace(permission), "default")),
	}
}
