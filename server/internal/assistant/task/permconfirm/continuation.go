package permconfirm

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// BindWorkspace checks a continuation's directories against the grant and, when they match, binds the task to the
// granted spelling. home and homeReal are the executing machine's, as its node reported them.
func BindWorkspace(grant db.TodoDecisionRow, home, homeReal, launcher, host, tier, runDir, machine, permission, capability string, sameMachine func(string, string) bool, cwd *string, workspace **assistantwire.TaskWorkspace) error {
	selection := assistantwire.TaskWorkspace{Mode: assistantwire.WorkspaceModeNone}
	if *workspace != nil {
		selection = **workspace
	}
	granted := func(dir string) string {
		return grantedSpelling(proto.ExpandHome(dir, home), grant.ExecutionWorkspace, home, homeReal)
	}
	expanded := granted(*cwd)
	selection.Existing = granted(selection.Existing)
	if err := ValidateExecutionGrant(grant, launcher, host, tier, expanded, granted(runDir),
		machine != "" && sameMachine(machine, grant.SourceMachine), machine != "", permission, capability,
		selection.Mode != assistantwire.WorkspaceModeNone, selection.Mode == assistantwire.WorkspaceModeExisting, selection.Existing); err != nil {
		return err
	}
	*cwd, *workspace = expanded, &selection
	return nil
}

// LaunchSpelling is the directory to launch in once the executing machine resolved an existing checkout to resolved.
// A continuation under an execution grant keeps bound, the spelling BindWorkspace gave it, when both name one directory
// through the machine's linked home: a node writes its home the linked way, which the launch check would otherwise read
// as a move. Every other launch, and every other directory, gets resolved.
func LaunchSpelling(decisionID, resolved, bound, home, homeReal string) string {
	if decisionID == "" {
		return resolved
	}
	return grantedSpelling(resolved, bound, home, homeReal)
}

// grantedSpelling returns granted when dir names the same directory through the machine's linked home (home -> homeReal),
// and dir unchanged otherwise. It compares strings only: the directories belong to the executing machine, which may not
// be the hub, so the hub's filesystem says nothing about them. A path that is not already clean is never rewritten,
// as cleaning link/.. lexically can name another directory, and neither is one when either home contains the other.
func grantedSpelling(dir, granted, home, homeReal string) string {
	if !proto.NodeAbs(dir) || !proto.NodeAbs(home) || !proto.NodeAbs(homeReal) ||
		proto.NodeClean(dir) != dir || proto.NodeClean(granted) != granted ||
		dirContains(home, homeReal) || dirContains(homeReal, home) ||
		proto.HomeNamed(dir, home, homeReal) != proto.HomeNamed(granted, home, homeReal) {
		return dir
	}
	return granted
}

// dirContains reports whether dir lies strictly inside parent, whichever separator the node writes.
func dirContains(parent, dir string) bool {
	slashed := func(p string) string {
		return strings.TrimSuffix(strings.ReplaceAll(proto.NodeKey(p), `\`, "/"), "/") + "/"
	}
	p, d := slashed(parent), slashed(dir)
	return p != d && strings.HasPrefix(d, p)
}

func CheckSelection(runtime, channel string, resolved assistantwire.ResolvedLaunchWire) error {
	if runtime != "" && runtime != resolved.Runtime || channel != "" && channel != resolved.Channel {
		return ErrExecutionPermissionChanged
	}
	return nil
}

func ExecutionSummary(grant db.TodoDecisionRow) string {
	if grant.ExecutionMode == "" {
		return ""
	}
	summary := fmt.Sprintf("Approved execution target: decision_id=%s machine=%q workspace=%q permission=%q", grant.ID, grant.SourceMachine, grant.ExecutionWorkspace, grant.ExecutionMode)
	if grant.ExecutionRole != "" {
		summary += fmt.Sprintf(" tier=%q", grant.ExecutionRole)
	}
	if grant.ExecutionLauncher != "" {
		summary += fmt.Sprintf(" launcher=%q", grant.ExecutionLauncher)
	}
	return summary + ". Omit permission in task_plan to reuse the approved mode."
}

type decisionReader interface {
	ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
}

func EscalationMessage(ctx context.Context, store decisionReader, todoID, decisionID string, needsApproval bool, linkedAt, scopeAt time.Time) string {
	const generic = "permission_escalation: decision_id must name a current owner card decision granting execution after this to-do's read-only predecessor started"
	if !needsApproval || linkedAt.IsZero() || store == nil {
		return generic
	}
	rows, err := store.ListTodoDecisions(ctx, todoID, false)
	if err != nil {
		return generic
	}
	decision, ok := FindContinuationDecisionCard(rows, todoID, decisionID, linkedAt, scopeAt)
	if !ok || decision.GrantsExecute {
		return generic
	}
	return "permission_escalation: the owner card option referenced by decision_id is not marked grants_execute: true; call task_review(verdict=\"needs_user\") to send a new confirmation card with a grants_execute: true option, or close the original read-only to-do first and start a new task with distinct_from naming it"
}

func ExecutionHandoff(ctx context.Context, store decisionReader, todoID, askID, mode, machine, session string) (string, error) {
	if store == nil {
		return "", ErrExecutionPermissionChanged
	}
	rows, err := store.ListTodoDecisions(ctx, todoID, false)
	if err != nil {
		return "", err
	}
	for _, row := range rows {
		if row.TodoID == todoID && row.AskID == askID && row.GrantsExecute && row.ExecutionMode == mode && row.SourceMachine == machine && row.SourceSession == session {
			return ExecutionSummary(row) + " The worker remains read-only. Use task_scope(work_mode=execute, decision_id=...) then task_plan(continues=...) to replace it.", nil
		}
	}
	return "", ErrExecutionPermissionChanged
}
