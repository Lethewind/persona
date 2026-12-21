package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

func (t *PlanTask) containerWorkspace() bool {
	return t.Workspace != nil && t.Workspace.Mode == workspaceContainer && t.Workspace.Container != nil
}

func (t *PlanTask) backendWorkspace() bool {
	if t.Workspace == nil {
		return false
	}
	return t.Workspace.Mode == workspaceBackend || t.Workspace.Mode == workspaceContainer
}

func (t *PlanTask) backendHost() string {
	if t.Workspace == nil {
		return ""
	}
	if t.Workspace.Mode == workspaceBackend && t.Workspace.Backend != nil {
		return t.Workspace.Backend.Host
	}
	if t.Workspace.Mode == workspaceContainer && t.Workspace.Container != nil {
		return t.Workspace.Container.Host
	}
	return ""
}

func (t *PlanTask) backendOperationID() string {
	if t.Workspace == nil {
		return ""
	}
	if t.Workspace.Mode == workspaceBackend && t.Workspace.Backend != nil {
		return t.Workspace.Backend.OperationID
	}
	if t.Workspace.Mode == workspaceContainer && t.Workspace.Container != nil {
		if t.Workspace.Container.OperationID != "" {
			return t.Workspace.Container.OperationID
		}
		if t.WorkspaceResolved != nil && t.WorkspaceResolved.OperationID != "" {
			return t.WorkspaceResolved.OperationID
		}
		if t.TodoID != "" && t.planID != "" {
			return "op_" + taskworkspace.Hash([]string{t.TodoID, t.planID, strconv.Itoa(t.planIndex), "container"})[:24]
		}
	}
	return ""
}

func applySavedBackendPlan(t *PlanTask, plan *workspacenaming.Plan, op string) {
	t.MachinePolicy, t.Cwd = machineFixed, plan.RootPath
	resolved := &TaskWorkspaceResolved{Machine: t.Machine, Path: t.Cwd, OperationID: op}
	for _, repo := range plan.Repositories {
		resolved.Repositories = append(resolved.Repositories, BackendLaunchRepository{RepositoryPlan: repo})
	}
	if len(plan.Repositories) == 1 {
		resolved.Branch = plan.Repositories[0].TaskBranch
	}
	t.WorkspaceResolved = resolved
}

func (s *Service) resolveSavedBackendPlan(ctx context.Context, t *PlanTask, id, op string, requireContainer bool) error {
	plan, err := s.managedWorkspace().ResolveSavedPlan(ctx, id, op, t.Machine, requireContainer)
	if err != nil {
		return err
	}
	applySavedBackendPlan(t, plan, op)
	return nil
}

func (s *Service) resolveBackendTask(ctx context.Context, t *PlanTask) error {
	if t.containerWorkspace() {
		return s.resolveContainerTask(ctx, t)
	}
	id := firstNonEmpty(t.TodoID, t.ReuseTodo)
	selection := t.Workspace.Backend
	if selection == nil || id == "" {
		return taskworkspace.Failure("invalid_input", "plan", "", "", "")
	}
	return s.resolveSavedBackendPlan(ctx, t, id, selection.OperationID, false)
}

func (s *Service) resolveContainerTask(ctx context.Context, t *PlanTask) error {
	sel := t.Workspace.Container
	if sel == nil {
		return taskworkspace.Failure("invalid_input", "plan", "", "", "")
	}
	existingID := firstNonEmpty(t.TodoID, t.ReuseTodo)
	if len(sel.SelectedRepoIDs) == 0 {
		if existingID == "" {
			return fmt.Errorf("workspace.container with operation_id only requires todo_id: %w", taskworkspace.Failure("invalid_input", "plan", sel.OperationID, "", ""))
		}
		return s.resolveSavedBackendPlan(ctx, t, existingID, sel.OperationID, true)
	}
	if _, ok := s.store().(todoRepositoryStore); !ok {
		return taskworkspace.Failure("store_unavailable", "plan", sel.OperationID, "", "")
	}
	plan, err := s.managedWorkspace().PreviewContainer(ctx, existingID, firstNonEmpty(existingID, t.ReservedTodoID), t.Title, managedworkspace.NewNamingRequest(sel.OperationID, t.Machine, repository.LayoutContainer, sel.SelectedRepoIDs, nil))
	if err != nil {
		return err
	}
	applySavedBackendPlan(t, plan, sel.OperationID)
	return nil
}

func (s *Service) createTaskTodoWithRepositories(ctx context.Context, id, title, notes, origin, planID, project, inboxItem string, repoIDs []string) (Todo, error) {
	row := s.newTaskTodoRow(ctx, id, title, notes, origin, planID, project, inboxItem, "", "")
	return s.insertTaskTodoWithRepositories(ctx, row, repoIDs, todoBlockerBindings{})
}

func (s *Service) insertTaskTodoWithRepositories(ctx context.Context, row db.TodoRow, repoIDs []string, blockers todoBlockerBindings) (Todo, error) {
	inputs, _ := managedworkspace.MergeContainerInputs(nil, repoIDs)
	var lastErr error
	for range 3 {
		doc, err := s.repositoryDocument(ctx)
		if err != nil {
			return Todo{}, err
		}
		rev := doc.Revision
		bindings := &repository.CreateBindings{CatalogRevision: &rev, Repositories: inputs}
		todo, err := s.insertTaskTodo(ctx, row, bindings, blockers)
		if err == nil {
			return todo, nil
		}
		lastErr = err
		if !errors.Is(err, repository.Problem("catalog_conflict")) {
			return Todo{}, err
		}
	}
	return Todo{}, lastErr
}

func (s *Service) ensureContainerTodoRepositories(ctx context.Context, todoID string, selected []string) error {
	var lastErr error
	for range 3 {
		set, err := s.readTodoRepositories(ctx, todoID)
		if err != nil {
			return err
		}
		inputs, added := managedworkspace.MergeContainerInputs(set.Repositories, selected)
		if !added {
			return nil
		}
		doc, err := s.repositoryDocument(ctx)
		if err != nil {
			return err
		}
		rev, catRev := set.Revision, doc.Revision
		_, err = s.setTodoRepositories(ctx, todoID, repository.SetInput{
			ExpectedRevision:        &rev,
			ExpectedCatalogRevision: &catRev,
			Repositories:            inputs,
		})
		if err == nil {
			return nil
		}
		lastErr = err
		if !errors.Is(err, repository.Problem("revision_conflict")) && !errors.Is(err, repository.Problem("catalog_conflict")) {
			return err
		}
	}
	return lastErr
}

func (s *Service) probeBackendWorkspaceStart(ctx context.Context, machine, op, cwd string) error {
	capabilities, err := s.managedWorkspace().Capabilities(ctx, machine, op, cwd)
	if err != nil {
		return err
	}
	if !capabilities.Start {
		return taskworkspace.Failure("unsupported", "capability", op, "", cwd)
	}
	return nil
}

func (s *Service) admitBackendTask(ctx context.Context, t *PlanTask) error {
	if t.planID == "" || t.TodoID == "" {
		return taskworkspace.Failure("invalid_input", "admission", "", "", "")
	}
	op := t.backendOperationID()
	if !workspacenaming.ValidOperationID(op) {
		return taskworkspace.Failure("invalid_input", "admission", op, "", "")
	}
	if t.containerWorkspace() && len(t.Workspace.Container.SelectedRepoIDs) > 0 {
		if err := s.probeBackendWorkspaceStart(ctx, t.Machine, op, t.Cwd); err != nil {
			return err
		}
		if err := s.ensureContainerTodoRepositories(ctx, t.TodoID, t.Workspace.Container.SelectedRepoIDs); err != nil {
			return err
		}
		if err := s.managedWorkspace().EnsurePlan(ctx, t.TodoID, managedworkspace.NewNamingRequest(op, t.Machine, repository.LayoutContainer, t.Workspace.Container.SelectedRepoIDs, nil)); err != nil {
			return err
		}
		if err := s.resolveSavedBackendPlan(ctx, t, t.TodoID, op, true); err != nil {
			return err
		}
	} else {
		if err := s.resolveBackendTask(ctx, t); err != nil {
			return err
		}
		if err := s.probeBackendWorkspaceStart(ctx, t.Machine, op, t.Cwd); err != nil {
			return err
		}
	}
	return s.admitPreparedTaskWorkspace(ctx, t, op)
}

func (s *Service) admitPreparedTaskWorkspace(ctx context.Context, t *PlanTask, op string) error {
	workspace := s.managedWorkspace()
	r, err := workspace.PrepareForAdmission(ctx, t.TodoID, op, t.Machine, t.Cwd, t.containerWorkspace())
	if err != nil {
		return err
	}
	for i := range t.WorkspaceResolved.Repositories {
		row := &t.WorkspaceResolved.Repositories[i]
		for _, repo := range r.Repositories {
			if repo.RepoID == row.RepoID {
				row.AbsolutePath, row.ResolvedRef, row.ResolvedCommit = repo.Path, repo.ResolvedRef, repo.ResolvedCommit
				break
			}
		}
	}
	// Every retry of this plan slot presents the same use. A different plan must first retire the old session.
	use := "launch_" + taskworkspace.Hash([]string{t.planID, strconv.Itoa(t.planIndex), r.OperationID})[:32]
	if t.nodeDispatchedWorkspace() {
		if owner, ownerPath := s.preclaimWorkspaceWithOwner(ctx, t.Machine, t.Cwd, t.TodoID, true); owner != nil {
			reason := managedworkspace.WorktreeInUseReason(s.lang(ctx), owner.ID, owner.Title, s.machineName(t.Machine), t.Cwd, ownerPath)
			return taskworkspace.FailureReason("worktree_in_use", "admission", op, "", t.Cwd, errors.New(reason))
		}
		t.WorkspaceResolved.Created = true
		s.resolveTaskRepo(ctx, t)
	}
	if err = workspace.ReleaseStoppedUses(ctx, r, use, true); err != nil {
		return err
	}
	req := r.Request()
	req.UseID = use
	t.WorkspaceResolved.BackendWorkspaceID, t.WorkspaceResolved.OperationID = r.WorkspaceID, r.OperationID
	if err = s.patchPlanTask(ctx, t.planID, t.planIndex, func(pt *PlanTask) {
		pt.Cwd, pt.MachinePolicy, pt.WorkspaceResolved = t.Cwd, machineFixed, t.WorkspaceResolved
		pt.Repo = t.Repo
	}); err != nil {
		return err
	}
	t.backendRequest = &req
	acquired, err := workspace.Acquire(ctx, t.TodoID, r.OperationID, use)
	if err != nil {
		var p *taskworkspace.Problem
		if acquired != nil && slices.Contains(acquired.Uses, use) && errors.As(err, &p) && p.Code != "operation_unknown" && p.Code != "operation_busy" {
			s.releaseUnusedBackendStart(ctx, t)
		}
	}
	return err
}

func (s *Service) startBackendTask(ctx context.Context, t *PlanTask, params map[string]any, out any) error {
	ctx, cancel := context.WithTimeout(ctx, taskStartTimeout)
	defer cancel()
	req := t.backendRequest
	if req == nil {
		return errors.New("backend workspace admission required")
	}
	if _, err := s.managedWorkspace().CheckUse(ctx, t.TodoID, req.OperationID, req.UseID); err != nil {
		return err
	}
	if t.Resolved == nil {
		if _, _, _, _, rerr := s.resolvePlanTask(ctx, t, launchadapt.DraftFromBackendWorkspace, nil); rerr != nil {
			return rerr
		}
	}
	if t.Resolved != nil {
		s.models().ApplyResolvedToParams(ctx, *t.Resolved, params)
	}
	envelope := *req
	envelope.TaskDispatch = t.nodeDispatchedWorkspace()
	params["backend_workspace"] = envelope
	if host := t.backendHost(); host != "" {
		params["host"] = host
	}
	if p := t.PermissionConfirmation; p != nil && (params["permission_mode"] != p.Effective || params["cwd"] != p.Workspace) {
		return permconfirm.ErrExecutionPermissionChanged
	}
	var result json.RawMessage
	if t.launchAttempted != nil {
		t.launchAttempted.Store(true)
	}
	err := s.call(ctx, t.Machine, DeviceSessionStart, params, &result)
	if err != nil {
		// A lost reply may hide a committed Node receipt. Reconcile the exact use.
		if startResultUnknown(err) {
			dirKey := s.taskDirKey(ctx, t.Machine)
			recoverCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartListTimeout)
			defer cancel()
			view, inspectErr := s.managedWorkspace().Inspect(recoverCtx, t.TodoID, req.OperationID)
			observed := view.Observation()
			if inspectErr == nil && observed != nil && observed.OperationID == req.OperationID && observed.WorkspaceID == req.WorkspaceID && observed.NodeOperationID == req.OperationID && observed.Launch != nil && observed.Launch.UseID == req.UseID && observed.Launch.SessionID != "" {
				session, ok := s.adoptStartedSession(recoverCtx, Device{ID: t.Machine}, "", t.Cwd, observed.Launch.SessionID, nil)
				if ok && dirKey(session.Cwd) == dirKey(t.Cwd) && !session.Archived && !session.Starting && session.StartError == "" && session.Status != proto.StatusOffline && session.Status != proto.StatusInterrupted {
					result, _ = json.Marshal(map[string]any{"session": session})
					return json.Unmarshal(result, out)
				}
			}
			// Fallback when the engine assigns its own session ID (for example, Antigravity ACP):
			// reconcile via start.status(op_id) or a newly-appeared unlinked session in this workspace (#21106).
			if rm, rsid, found, _, _ := s.startedMeanwhile(recoverCtx, *t); found && rm == t.Machine && rsid != "" {
				session, ok := s.adoptStartedSession(recoverCtx, Device{ID: t.Machine}, "", t.Cwd, rsid, nil)
				if !ok {
					session = proto.Session{SessionID: rsid, MachineID: t.Machine, Cwd: t.Cwd, Status: proto.StatusWorking}
				}
				if dirKey(session.Cwd) == dirKey(t.Cwd) && !session.Archived && !session.Starting && session.StartError == "" && session.Status != proto.StatusOffline && session.Status != proto.StatusInterrupted {
					result, _ = json.Marshal(map[string]any{"session": session})
					return json.Unmarshal(result, out)
				}
			}
			unknown := taskworkspace.FailureReason("operation_unknown", "start", req.OperationID, "", t.Cwd, err)
			if inspectErr != nil {
				unknown.Reason = err.Error() + "; reconcile inspect failed: " + inspectErr.Error()
			}
			return unknown
		}
		return err
	}
	var answer struct {
		Error *taskworkspace.Problem `json:"error"`
	}
	if err = json.Unmarshal(result, &answer); err != nil {
		return err
	}
	if answer.Error != nil {
		return answer.Error
	}
	return json.Unmarshal(result, out)
}

// nodeMethod is the method a device call goes out as: a session.start that carries an admitted backend workspace
// (startBackendTask) goes to the node's backend start, after call has handled it as the session.start it is. Every
// other call keeps its method. A classifier only, like tracksNodeWrite: call stays the transport its callers start
// through, and they are the start paths (start_paths_test.go).
func nodeMethod(method string, params any) string {
	fields, ok := params.(map[string]any)
	if !ok || method != DeviceSessionStart {
		return method
	}
	if _, managed := fields["backend_workspace"].(taskworkspace.Request); managed {
		return devicewire.MethodStartBackendSession
	}
	return method
}

func (s *Service) releaseUnusedBackendStart(ctx context.Context, t *PlanTask) {
	req := t.backendRequest
	if req == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	// Node holds its launch lock through dispatch. A live or ambiguous receipt refuses release.
	_, err := s.managedWorkspace().Release(ctx, t.TodoID, req.OperationID, req.UseID)
	if err != nil {
		s.logf("task %s: workspace use retained: %v", t.TodoID, err)
	}
}
