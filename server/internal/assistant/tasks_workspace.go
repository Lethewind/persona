package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/dispatchworkspace/dispatchworkspaceadapt"
	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

const (
	workspaceBackend   = assistantwire.WorkspaceModeBackend
	workspaceContainer = assistantwire.WorkspaceModeContainer
	workspaceNew       = assistantwire.WorkspaceModeNew
	workspaceExisting  = assistantwire.WorkspaceModeExisting
	workspaceNone      = assistantwire.WorkspaceModeNone
	workspaceScratch   = assistantwire.WorkspaceModeScratch
	workspaceSpace     = assistantwire.WorkspaceModeSpace
	preferExisting     = "prefer-existing"
	preferNew          = "prefer-new"
)

// TaskWorkspace and its selection types are the assistantwire contract so their JSON parsing stays out of the
// assistant root package.
type TaskWorkspace = assistantwire.TaskWorkspace
type BackendWorkspaceSelection = assistantwire.BackendWorkspaceSelection
type ContainerWorkspaceSelection = assistantwire.ContainerWorkspaceSelection

type BackendLaunchRepository = assistantwire.BackendLaunchRepository
type TaskWorkspaceResolved = assistantwire.TaskWorkspaceResolved

func (t *PlanTask) scratchWorkspace() bool {
	return t.Workspace != nil && t.Workspace.Mode == workspaceScratch
}

func (t *PlanTask) spaceWorkspace() bool {
	return t.Workspace != nil && t.Workspace.Mode == workspaceSpace
}

func (s *Service) prepareScratchWorkspace(ctx context.Context, t *PlanTask, dryRun bool) (nodeproto.ScratchWorkspaceResult, error) {
	id := firstNonEmpty(t.TodoID, t.ReuseTodo, t.ReservedTodoID)
	if !nodeproto.ValidScratchID(id) {
		return nodeproto.ScratchWorkspaceResult{}, &rpc.Error{
			Code:    "invalid_scratch_id",
			Message: fmt.Sprintf("invalid scratch workspace identifier %q", id),
		}
	}
	m, hasMachine := s.machineByName(ctx, t.Machine)
	label := t.Machine
	if hasMachine {
		label = firstNonEmpty(m.Name, m.ID)
		if !m.ScratchWorkspace {
			return nodeproto.ScratchWorkspaceResult{}, spacework.ScratchUnsupportedError(s.lang(ctx), label)
		}
	}
	var res nodeproto.ScratchWorkspaceResult
	callCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	err := s.call(callCtx, t.Machine, nodeproto.MethodWorkspaceScratchPrepare, nodeproto.ScratchWorkspaceRequest{
		TodoID: nodeproto.ScratchID(id),
		DryRun: dryRun,
	}, &res)
	if err != nil {
		if spacework.UnknownWorkspacePrepare(err) {
			return nodeproto.ScratchWorkspaceResult{}, spacework.ScratchUnsupportedError(s.lang(ctx), label)
		}
		return nodeproto.ScratchWorkspaceResult{}, err
	}
	if !proto.NodeAbs(res.Path) {
		return nodeproto.ScratchWorkspaceResult{}, i18n.ErrEnglish("assistant-tasks_workspace.scratch_path")
	}
	if hasMachine && assistantWorkspace(m, res.Path) {
		return nodeproto.ScratchWorkspaceResult{}, i18n.Err("rpc-errors.agent_assistant_workspace")
	}
	return res, nil
}

// Only managed requests and omitted directories use space placement.
func (s *Service) normalizeDispatchWorkspace(ctx context.Context, hintMachine, session string, t *PlanTask) error {
	if t == nil {
		return nil
	}
	workspace := ""
	if t.Workspace != nil {
		workspace = t.Workspace.Mode
	}
	// An empty in-place request needs no Space lookup, even if its host is unavailable.
	var caller string
	if workspace != workspaceNone || strings.TrimSpace(t.Cwd) != "" {
		caller, _ = s.selfSpace(ctx, session)
	}
	host := s.conversationMachine(ctx, session, hintMachine)
	hostMachine, hasHost := s.machineByName(ctx, host)
	spaceDir := ""
	callerTrack, hasCallerTrack := s.trackEntryOf(ctx, caller)
	if caller != "" && hasHost && hasCallerTrack {
		spaceDir = spacework.SpaceDir(hostMachine.DataDir, hostMachine.Home, callerTrack.DirName)
	}
	requested := strings.TrimSpace(t.Machine)
	m, hasMachine := s.machineByName(ctx, firstNonEmpty(requested, host))
	remoteAllowed := func() bool {
		legacyWork := slices.ContainsFunc(s.hello(ctx).Assistant.WorkMachines, func(id string) bool {
			return s.sameMachine(id, m.ID)
		})
		return spacework.RemoteHostAllowed(caller, s.trackPolicy(ctx, caller).DenyMainRead, caller == SpaceHealth,
			m.Online, s.machinePending(ctx, m.ID), legacyWork, documentFleet{s}.Announced(m.ID))
	}
	bindSpace := func(w *TaskWorkspace) error {
		if host == "" || spaceDir == "" {
			return i18n.Err("assistant-tasks_workspace.space_dir_unknown")
		}
		if requested != "" && !hasMachine {
			return fmt.Errorf("unknown machine %q (machines: %s)", requested, s.machineIDs(ctx))
		}
		target := hostMachine
		if requested != "" && !s.sameMachine(m.ID, hostMachine.ID) {
			if !remoteAllowed() {
				return i18n.Err("assistant-tasks_workspace.space_host_required")
			}
			target, spaceDir = m, spacework.SpaceDir(m.DataDir, m.Home, callerTrack.DirName)
			t.prepareSpaceFirst = true
		}
		w.SpaceDir = spaceDir
		t.Cwd, t.Workspace = "", w
		s.pinSpaceTaskToHost(ctx, target, t)
		return nil
	}
	cwd := t.Cwd
	if hasMachine {
		cwd = proto.ExpandHome(cwd, m.Home)
	}
	if t.spaceWorkspace() {
		if caller == "" {
			return i18n.Err("rpc-errors.agent_assistant_workspace")
		}
		if t.Workspace.Space != caller {
			return i18n.Err("assistant-tasks_workspace.space_cross")
		}
		if failure := dispatchworkspaceadapt.ValidateSpaceTarget(t.Workspace.TargetSubpath); failure.Failure != "" {
			return i18n.Err("assistant-tasks_workspace.space_system_path")
		}
		if t.Cwd != "" {
			w := t.WorkspaceResolved
			if w == nil || (!w.Created && !w.Reused) || w.Path == "" || !spacework.PathWithin(t.Cwd, w.Path) {
				return i18n.Err("assistant-tasks_workspace.space_system_path")
			}
		}
		return bindSpace(t.Workspace)
	}
	cat := workdirCatalog(m, s.tracks(ctx))
	owner, verdict := cat.JudgeWorkdirForCaller(identity.NodePath(cwd), caller)
	if caller != "" && spaceDir == "" && (t.Cwd == "" || owner.Slug == caller) {
		return i18n.Err("assistant-tasks_workspace.space_dir_unknown")
	}
	if verdict.Rejected() {
		if caller == "" || verdict == spaceprofile.WorkdirVerdictRejectAssistant() {
			return i18n.Err("rpc-errors.agent_assistant_workspace")
		}
		if verdict == spaceprofile.WorkdirVerdictRejectCrossSpace() {
			return i18n.Err("assistant-tasks_workspace.space_cross")
		}
		return i18n.Err("assistant-tasks_workspace.space_workdir_required")
	}
	result := dispatchworkspaceadapt.Resolve(dispatchworkspaceadapt.Record{
		CallerSpace: caller, SpaceDir: spaceDir, Cwd: cwd, Workspace: workspace,
		ForeignSpace: owner.Slug,
	})
	switch result.Failure {
	case "":
	case "dispatchworkspace.none_requires_cwd":
		return i18n.Err("assistant-tasks_workspace.none_requires_cwd")
	case "dispatchworkspace.cwd.required":
		return nil // the existing title/prompt/cwd check keeps its message
	case "dispatchworkspace.cwd.main_assistant":
		return i18n.Err("rpc-errors.agent_assistant_workspace")
	case "dispatchworkspace.cwd.cross_space":
		if caller == "" {
			return i18n.Err("rpc-errors.agent_assistant_workspace")
		}
		return i18n.Err("assistant-tasks_workspace.space_cross")
	case "dispatchworkspace.scratch_with_cwd":
		return fmt.Errorf("workspace %q cannot be combined with cwd; omit cwd to use a managed scratch directory", workspaceScratch)
	case "dispatchworkspace.space_dir_unknown":
		return i18n.Err("assistant-tasks_workspace.space_dir_unknown")
	default:
		return i18n.Err("assistant-tasks_workspace.space_system_path")
	}
	if owner.Slug != "" {
		target := hostMachine
		if requested != "" && !s.sameMachine(m.ID, hostMachine.ID) {
			if !hasMachine || !remoteAllowed() {
				return i18n.Err("assistant-tasks_workspace.space_host_required")
			}
			target = m
		}
		s.pinSpaceTaskToHost(ctx, target, t)
	}
	switch result.Mode {
	case "space":
		return bindSpace(&TaskWorkspace{Mode: workspaceSpace, Space: result.Space, TargetSubpath: result.TargetSubpath})
	case "scratch":
		if caller != "" && t.Machine == "" && t.MachinePolicy != machineFlexible && hasHost && hostMachine.ScratchWorkspace {
			s.pinSpaceTaskToHost(ctx, hostMachine, t)
		}
	}
	return nil
}

func (s *Service) pinSpaceTaskToHost(ctx context.Context, m Device, t *PlanTask) {
	t.Machine, t.MachinePolicy = m.ID, machineFixed
	if s.isHubDevice(ctx, m) && (t.PlacementConstraints == nil || len(t.PlacementConstraints.CandidateMachines) == 0) {
		if t.PlacementConstraints == nil {
			t.PlacementConstraints = &assistantwire.PlacementConstraints{}
		}
		t.PlacementConstraints.RequireHub = true
	}
}

// prepareSpaceWorkspace asks the Space host for the sibling-isolated cwd. A node from before the capability uses
// scratch on that same machine, never a different computer.
func (s *Service) prepareSpaceWorkspace(ctx context.Context, t *PlanTask, dryRun bool) (nodeproto.SpaceWorkspaceResult, error) {
	id := firstNonEmpty(t.TodoID, t.ReuseTodo, t.ReservedTodoID)
	if !nodeproto.ValidScratchID(id) {
		return nodeproto.SpaceWorkspaceResult{}, &rpc.Error{Code: "invalid_scratch_id", Message: fmt.Sprintf("invalid space workspace identifier %q", id)}
	}
	m, hasMachine := s.machineByName(ctx, t.Machine)
	if hasMachine && !m.SpaceWorkspace {
		return s.prepareSpaceScratchFallback(ctx, t, dryRun)
	}
	if t.prepareSpaceFirst && !dryRun {
		prepared, err := s.prepareSpace(ctx, t.Machine, t.Workspace.Space)
		if err != nil {
			return nodeproto.SpaceWorkspaceResult{}, err
		}
		t.prepareSpaceFirst = false
		if prepared != "" {
			t.Workspace.SpaceDir = prepared
		}
	}
	spaceDir := t.Workspace.SpaceDir
	if spaceDir == "" && hasMachine {
		if track, ok := s.trackEntryOf(ctx, t.Workspace.Space); ok {
			spaceDir = spacework.SpaceDir(m.DataDir, m.Home, track.DirName)
			t.Workspace.SpaceDir = spaceDir
		}
	}
	if spaceDir == "" {
		return nodeproto.SpaceWorkspaceResult{}, i18n.ErrEnglish("assistant-tasks_workspace.space_dir_unknown")
	}
	var categories []string
	categoriesKnown := false
	if track, ok := s.trackEntryOf(ctx, t.Workspace.Space); ok {
		categories, categoriesKnown = track.DefaultCategories, true
	}
	categories = append(categories, t.MemoryTopic...)
	var res nodeproto.SpaceWorkspaceResult
	callCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	err := s.call(callCtx, t.Machine, nodeproto.MethodWorkspaceSpacePrepare, nodeproto.SpaceWorkspaceRequest{
		TodoID: nodeproto.ScratchID(id), Slug: t.Workspace.Space, SpaceDir: spaceDir,
		TargetSubpath: t.Workspace.TargetSubpath, Categories: categories, CategoriesKnown: categoriesKnown,
		Readonly: t.Readonly, DryRun: dryRun,
	}, &res)
	if err != nil {
		if spacework.UnknownWorkspacePrepare(err) {
			return s.prepareSpaceScratchFallback(ctx, t, dryRun)
		}
		return nodeproto.SpaceWorkspaceResult{}, err
	}
	if !proto.NodeAbs(res.Path) {
		return nodeproto.SpaceWorkspaceResult{}, i18n.ErrEnglish("assistant-tasks_workspace.scratch_path")
	}
	if res.SpaceDir == "" {
		res.SpaceDir = spaceDir
	}
	if res.TargetDir == "" && t.Workspace.TargetSubpath != "" {
		res.TargetDir = proto.NodeClean(path.Join(spaceDir, t.Workspace.TargetSubpath))
	}
	if hasMachine && assistantWorkspace(m, res.Path) {
		return nodeproto.SpaceWorkspaceResult{}, i18n.Err("rpc-errors.agent_assistant_workspace")
	}
	return res, nil
}

func (s *Service) prepareSpaceScratchFallback(ctx context.Context, t *PlanTask, dryRun bool) (nodeproto.SpaceWorkspaceResult, error) {
	scratch, err := s.prepareScratchWorkspace(ctx, t, dryRun)
	if err != nil {
		return nodeproto.SpaceWorkspaceResult{}, err
	}
	res := nodeproto.SpaceWorkspaceResult{Path: scratch.Path, SpaceDir: t.Workspace.SpaceDir, Created: scratch.Created, Reused: scratch.Reused}
	if t.Workspace.SpaceDir != "" && t.Workspace.TargetSubpath != "" {
		res.TargetDir = proto.NodeClean(path.Join(t.Workspace.SpaceDir, t.Workspace.TargetSubpath))
	}
	return res, nil
}

// withSpaceTaskPrompt adds the Space data-access boundary to a worker's first prompt. The paths come from the
// node-verified preparation result or the stored resolved workspace, never from the model.
func (s *Service) withSpaceTaskPrompt(ctx context.Context, prompt string, ws *TaskWorkspace, res nodeproto.SpaceWorkspaceResult, readonly bool) string {
	if ws == nil || ws.Mode != workspaceSpace || res.SpaceDir == "" {
		return prompt
	}
	return prompt + "\n\n" + prompts.RenderSpaceTaskWorkspace(prompts.SpaceTaskWorkspace{
		Language: answerLanguage(s.hello(ctx).Locale), SpaceDir: res.SpaceDir, TargetDir: res.TargetDir, Readonly: readonly,
	})
}

func validWorkspacePreference(v string) bool {
	return v == preferExisting || v == preferNew
}

func (s *Service) taskWorkspacePreference(ctx context.Context) string {
	return workspacePreferenceOf(s.settings(ctx))
}

func workspacePreferenceOf(cfg Settings) string {
	if cfg.TaskWorkspacePreference == preferNew {
		return preferNew
	}
	return preferExisting
}

func (s *Service) taskWorkspaceResolve(ctx context.Context, machine, path string) (proto.Workspace, error) {
	key := taskDirCacheKey(machine, path)
	return s.tasks.dirMeta.workspace.getOrFetch(
		ctx,
		s.taskMetaNow,
		key,
		key,
		12*time.Second,
		func(ws proto.Workspace) bool {
			return ws.Available && proto.NodeAbs(ws.Cwd)
		},
		func(ws proto.Workspace) []string {
			if ws.Available && proto.NodeAbs(ws.Cwd) {
				return []string{taskDirCacheKey(machine, ws.Cwd)}
			}
			return nil
		},
		func(callCtx context.Context) (proto.Workspace, error) {
			var ws proto.Workspace
			if err := s.call(callCtx, machine, "workspace.resolve", map[string]any{"path": path, "terminal": true}, &ws); err != nil {
				return proto.Workspace{}, err
			}
			return ws, nil
		},
	)
}

func (s *Service) resolveTaskWorkspace(ctx context.Context, t *PlanTask) error {
	return s.resolveTaskWorkspaceForDispatch(ctx, t, true)
}

func (s *Service) resolveTaskWorkspaceForDispatch(ctx context.Context, t *PlanTask, prepareOnNode bool) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	if t.ReservedTodoID == "" {
		t.ReservedTodoID = firstNonEmpty(t.ReuseTodo, t.TodoID, "todo_"+randomHex(8))
	}
	if t.backendWorkspace() {
		return s.resolveBackendTask(ctx, t)
	}
	t.dispatchedWorkspace = nil
	if w := t.WorkspaceResolved; t.Workspace != nil && (t.Workspace.Mode == workspaceNew || t.Workspace.Mode == workspaceScratch || t.Workspace.Mode == workspaceSpace) && w != nil &&
		(w.Created || w.Reused || t.nodeDispatchedWorkspace()) {
		if w.Machine != t.Machine {
			return i18n.ErrEnglish("assistant-tasks_workspace.machine_local", i18n.Args{"from": w.Machine, "to": t.Machine})
		}
		return nil
	}
	var sourceCwd, sourceAsked string // the inferred cwd's workspace, and the other task that writes there
	var owner *Todo
	var prepared bool
	var prep proto.WorktreePrepare
	var prepErr error
	t.cwdStatus, t.cwdStatusOf, t.cwdStatusResolved = nil, "", "" // never an answer about a folder an earlier resolve asked of
	if t.Workspace == nil || t.WorkspaceInferred {
		mode := workspaceNone
		queueExisting := false
		if !t.Readonly {
			if repoIDs := s.inferredSharedBranchContainerRepos(ctx, *t); len(repoIDs) >= 2 {
				t.Workspace = &TaskWorkspace{
					Mode:      workspaceContainer,
					Container: &ContainerWorkspaceSelection{SelectedRepoIDs: repoIDs},
				}
				t.WorkspaceInferred = true
				return s.resolveContainerTask(ctx, t)
			}
			st, err := s.taskWorktreeStatus(ctx, t.Machine, t.Cwd, 12*time.Second)
			if err != nil {
				return fmt.Errorf("%s: %w", i18n.T(s.lang(ctx), "assistant-tasks_workspace.infer", i18n.Args{"machine": t.Machine}), err)
			}
			t.cwdStatus, t.cwdStatusOf = &st, t.Machine+"\x00"+proto.NodeClean(t.Cwd)
			if st.Path != "" {
				mode = workspaceExisting
				_, hasSharedRepo := s.anySharedBranchRepository(ctx)
				eagerPrepare := !hasSharedRepo && s.taskWorkspacePreference(ctx) == preferNew
				var source proto.Workspace
				var sourceErr error
				if eagerPrepare {
					prepared = true
					var engineSkipped bool
					prepCtx, cancelPrep := context.WithCancel(ctx)
					var wg sync.WaitGroup
					wg.Add(1)
					go func() {
						defer wg.Done()
						if prepareOnNode && !s.enginePathAllowed(prepCtx, t) {
							engineSkipped = true
							return
						}
						prepErr = s.prepareTaskWorktree(prepCtx, t, map[string]any{"cwd": t.Cwd}, &prep)
					}()
					source, sourceErr = s.taskWorkspaceResolve(ctx, t.Machine, t.Cwd)
					if sourceErr != nil || !source.Available || !proto.NodeAbs(source.Cwd) {
						cancelPrep()
					}
					wg.Wait()
					cancelPrep()
					prepared = !engineSkipped // skipped: the engine is asked later only if the node turns out to need it
				} else {
					source, sourceErr = s.taskWorkspaceResolve(ctx, t.Machine, t.Cwd)
				}
				if sourceErr != nil {
					return fmt.Errorf("%s: %w", i18n.T(s.lang(ctx), "assistant-tasks_workspace.resolve", i18n.Args{"path": t.Cwd}), sourceErr)
				}
				if !source.Available || !proto.NodeAbs(source.Cwd) {
					return i18n.ErrEnglish("assistant-tasks_workspace.unavailable", i18n.Args{"path": t.Cwd})
				}
				sourceAsked, sourceCwd = t.Cwd, source.Cwd
				t.cwdStatusResolved = t.Machine + "\x00" + proto.NodeClean(source.Cwd)
				s.aliasTaskWorktreeStatus(t.Machine, t.Cwd, source.Cwd)
				owner = s.taskWorkspaceOwner(ctx, t.Machine, source.Cwd, firstNonEmpty(t.TodoID, t.ReuseTodo))
				if hasSharedRepo && s.resolvedTaskWorkflow(ctx, *t) == repository.TaskWorkflowSharedBranch {
					mode = workspaceExisting
					queueExisting = true
				} else if eagerPrepare || s.taskWorkspacePreference(ctx) == preferNew || owner != nil {
					mode = workspaceNew
				}
			}
		}
		t.Workspace = &TaskWorkspace{Mode: mode}
		if mode == workspaceExisting {
			t.Workspace.Existing = t.Cwd
			t.Workspace.Queue = queueExisting
		}
		t.WorkspaceInferred = true
	}
	res := &TaskWorkspaceResolved{Machine: t.Machine, Path: proto.NodeClean(t.Cwd)}
	switch t.Workspace.Mode {
	case workspaceNone:
	case workspaceScratch:
		scratchRes, err := s.prepareScratchWorkspace(ctx, t, true)
		if err != nil {
			return err
		}
		res.Path = proto.NodeClean(scratchRes.Path)
	case workspaceSpace:
		spaceRes, err := s.prepareSpaceWorkspace(ctx, t, true)
		if err != nil {
			return err
		}
		res.Path, res.SpaceDir, res.TargetDir = proto.NodeClean(spaceRes.Path), spaceRes.SpaceDir, spaceRes.TargetDir
	case workspaceExisting:
		selected := t.Workspace.Existing
		if selected == "" {
			return fmt.Errorf("workspace.existing requires a cwd or workspace_id")
		}
		if m, ok := s.machineByName(ctx, t.Machine); ok {
			selected = proto.ExpandHome(selected, m.Home)
		}
		if sourceCwd != "" && (selected == sourceAsked || proto.NodeClean(selected) == proto.NodeClean(sourceAsked)) {
			res.Path = proto.NodeClean(sourceCwd)
			break
		}
		if !proto.NodeAbs(selected) {
			var list proto.WorkspacesResponse
			if err := s.call(ctx, t.Machine, "workspaces.list", map[string]any{}, &list); err != nil {
				return fmt.Errorf("%s: %w", i18n.T(s.lang(ctx), "assistant-tasks_workspace.list", i18n.Args{"machine": t.Machine}), err)
			}
			var found bool
			for _, w := range list.Workspaces {
				qualified := qualifyWorkspace(t.Machine, w)
				if w.ID == selected || qualified.ID == selected {
					if !w.Available || w.Cwd == "" {
						return i18n.ErrEnglish("assistant-tasks_workspace.catalog_unavailable", i18n.Args{"workspace": selected, "machine": t.Machine})
					}
					selected, res.WorkspaceID, res.Branch = w.Cwd, w.ID, w.Branch
					found = true
					break
				}
			}
			if !found {
				return i18n.ErrEnglish("assistant-tasks_workspace.not_found", i18n.Args{"workspace": selected, "machine": t.Machine})
			}
		}
		resolved, err := s.taskWorkspaceResolve(ctx, t.Machine, selected)
		if err != nil {
			return fmt.Errorf("%s: %w", i18n.T(s.lang(ctx), "assistant-tasks_workspace.resolve", i18n.Args{"path": selected}), err)
		}
		if !resolved.Available || !proto.NodeAbs(resolved.Cwd) {
			return i18n.ErrEnglish("assistant-tasks_workspace.unavailable", i18n.Args{"path": selected})
		}
		res.Path = proto.NodeClean(resolved.Cwd)
	case workspaceNew:
		if prepareOnNode {
			resolved, err := s.previewDispatchedWorkspace(ctx, t, res)
			if err != nil {
				return err
			}
			if resolved {
				t.WorkspaceResolved = res
				return nil
			}
		}
		res.Branch = firstNonEmpty(t.Workspace.Branch, "task/"+firstNonEmpty(t.TodoID, t.ReservedTodoID))
		if !prepared {
			prepErr = s.prepareTaskWorktree(ctx, t, map[string]any{"cwd": t.Cwd}, &prep)
		}
		if prepErr == nil {
			if !proto.NodeAbs(prep.Path) {
				return i18n.ErrEnglish("assistant-tasks_workspace.engine_path")
			}
			res.Path = proto.NodeJoin(prep.Path, herdr.WorktreeDirName(res.Branch))
		}
		if prepErr != nil {
			if taskworkspace.RepositoryWithoutCommits(prepErr) {
				if !t.WorkspaceInferred || sourceCwd == "" {
					return i18n.ErrEnglish("assistant-tasks_workspace.no_commits", i18n.Args{"machine": t.Machine, "path": t.Cwd})
				}
				if owner != nil {
					return i18n.ErrEnglish("assistant-tasks_workspace.busy_no_commits",
						i18n.Args{"id": owner.ID, "title": owner.Title, "machine": t.Machine, "path": sourceCwd})
				}
				res.Branch = ""
				t.Workspace, res.Path = &TaskWorkspace{Mode: workspaceExisting, Existing: t.Cwd}, proto.NodeClean(sourceCwd)
				break
			}
			if t.WorkspaceInferred && sourceCwd != "" && taskworkspace.EngineCannotPrepare(prepErr) {
				res.Branch = ""
				if owner != nil {
					t.Workspace, res.Shared = &TaskWorkspace{Mode: workspaceNone}, true
				} else {
					t.Workspace, res.Path = &TaskWorkspace{Mode: workspaceExisting, Existing: t.Cwd}, proto.NodeClean(sourceCwd)
				}
				break
			}
			return fmt.Errorf("%s: %w", i18n.T(s.lang(ctx), "assistant-tasks_workspace.prepare", i18n.Args{"machine": t.Machine}), prepErr)
		}
	default:
		return fmt.Errorf("unknown task workspace policy %q", t.Workspace.Mode)
	}
	if t.Workspace.Mode == workspaceExisting {
		res.Origin = repositorywire.WorkspaceOriginBorrowedLocal
	}
	t.WorkspaceResolved = res
	return nil
}

func (s *Service) taskWorkspaceOwner(ctx context.Context, machine, cwd, except string) *Todo {
	owner, _ := s.taskWorkspaceOccupant(ctx, machine, cwd, except, false)
	return owner
}

func (s *Service) taskWorkspaceOccupant(ctx context.Context, machine, cwd, except string, isolated bool) (*Todo, string) {
	key, container := s.taskDirScope(ctx, machine)
	machine, want := s.effectiveBoardMachine(machine), key(cwd)
	// Only an ancestor conflict needs Git evidence. Path is the checkout
	// containing cwd, whereas Root can name a linked worktree's main checkout.
	checkout := sync.OnceValue(func() string {
		st, err := s.taskWorktreeStatus(ctx, machine, cwd, repoLookup)
		if err != nil || !proto.NodeAbs(st.Path) {
			return ""
		}
		top := key(st.Path)
		if !spacework.PathWithin(want, top) {
			return ""
		}
		return managedworkspace.DirSlash(top)
	})
	isContainer := func(dir string) bool {
		return container(dir) || (managedworkspace.DirUnder(managedworkspace.DirSlash(want), dir) && managedworkspace.DirUnder(checkout(), dir))
	}
	overlaps := func(dir string) bool {
		if isolated {
			return managedworkspace.DirsOverlapIsolatedWorktree(key(dir), want)
		}
		return managedworkspace.DirsOverlap(key(dir), want, isContainer)
	}
	// Checking an ancestor may call the node. Never hold tasks.mu across that call.
	s.tasks.mu.Lock()
	claims := maps.Clone(s.tasks.workspaceClaims)
	s.tasks.mu.Unlock()
	owner, ownerDir := claims[machine+"\x00"+want], cwd
	if owner == "" || owner == except {
		owner, ownerDir = "", ""
		for claim, id := range claims {
			m, dir, ok := strings.Cut(claim, "\x00")
			if ok && m == machine && id != except && overlaps(dir) {
				owner, ownerDir = id, dir
				break
			}
		}
	}
	if owner != "" {
		if t, ok := s.todoNow(owner); ok {
			return &t, ownerDir
		}
	}
	for _, t := range s.todosWhere(ctx, "*", func(t *Todo) bool { return t.ID != except && t.DoneAt == nil && !t.Cancelled() }) {
		for _, a := range t.Agents {
			if s.effectiveBoardMachine(a.MachineID) == machine && overlaps(a.Cwd) && s.taskAgentHoldsWorkspace(ctx, a) {
				return &t, a.Cwd
			}
		}
	}
	return nil, ""
}

func (s *Service) taskAgentHoldsWorkspace(ctx context.Context, a TodoAgent) bool {
	if a.ReleasedAt != nil || a.DismissedAt != nil || a.StartError != "" {
		return false
	}
	stopped, _ := s.todoAgentStopPresence(ctx, a)
	return !stopped
}

func (s *Service) taskDirScope(ctx context.Context, machine string) (key func(string) string, container func(string) bool) {
	m, ok := s.machineByName(ctx, machine)
	if effective := s.effectiveBoardMachine(machine); !ok && effective != machine {
		m, _ = s.machineByName(ctx, effective)
	}
	return managedworkspace.DirScope(s.settings(ctx).WorkspaceRules, m.Home, m.HomeReal)
}

func (s *Service) taskDirKey(ctx context.Context, machine string) func(string) string {
	key, _ := s.taskDirScope(ctx, machine)
	return key
}

func homeDirKey(dir, home, real string) string { return managedworkspace.HomeDirKey(dir, home, real) }

func (s *Service) admitTaskWorkspace(ctx context.Context, t *PlanTask) error {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	if t.backendWorkspace() {
		return s.admitBackendTask(ctx, t)
	}
	if err := s.recoverDispatchedWorkspace(ctx, t); err != nil {
		return err
	}
	if t.nodeDispatchedWorkspace() {
		if t.WorkspaceResolved.Machine != t.Machine {
			return i18n.ErrEnglish("assistant-tasks_workspace.machine_local", i18n.Args{"from": t.WorkspaceResolved.Machine, "to": t.Machine})
		}
		return s.admitDispatchedWorkspace(ctx, t)
	}
	s.tasks.workspaceMu.Lock()
	locked := true
	defer func() {
		if locked {
			s.tasks.workspaceMu.Unlock()
		}
	}()
	prepared := t.WorkspaceResolved != nil && (t.WorkspaceResolved.Created || t.WorkspaceResolved.Reused)
	if prepared && t.WorkspaceResolved.Machine != t.Machine {
		return i18n.ErrEnglish("assistant-tasks_workspace.machine_local", i18n.Args{"from": t.WorkspaceResolved.Machine, "to": t.Machine})
	}
	if t.scratchWorkspace() || t.spaceWorkspace() {
		if t.ReservedTodoID == "" {
			t.ReservedTodoID = firstNonEmpty(t.ReuseTodo, t.TodoID, "todo_"+randomHex(8))
		}
		var resolved TaskWorkspaceResolved
		if t.spaceWorkspace() {
			spaceRes, err := s.prepareSpaceWorkspace(ctx, t, false)
			if err != nil {
				return err
			}
			resolved = TaskWorkspaceResolved{Machine: t.Machine, Path: proto.NodeClean(spaceRes.Path),
				SpaceDir: spaceRes.SpaceDir, TargetDir: spaceRes.TargetDir, Created: spaceRes.Created, Reused: spaceRes.Reused}
		} else {
			scratchRes, err := s.prepareScratchWorkspace(ctx, t, false)
			if err != nil {
				var re *rpc.Error
				var line *i18n.Message
				if (errors.As(err, &re) && (re.Code == "scratch_unsupported" || re.Code == "agent_assistant_workspace")) ||
					(errors.As(err, &line) && line.Key == "rpc-errors.agent_assistant_workspace") {
					return err
				}
				return fmt.Errorf("%s: %w", i18n.T(s.lang(ctx), "assistant-tasks_workspace.scratch_create"), err)
			}
			resolved = TaskWorkspaceResolved{Machine: t.Machine, Path: proto.NodeClean(scratchRes.Path),
				Created: scratchRes.Created, Reused: scratchRes.Reused}
		}
		t.WorkspaceResolved = &resolved
		t.MachinePolicy = machineFixed
	} else if !prepared {
		if err := s.resolveTaskWorkspaceForDispatch(ctx, t, t.planID != "" && t.inPane == ""); err != nil {
			return err
		}
		if t.Workspace.Mode == workspaceNew {
			if t.dispatchedWorkspace != nil && t.dispatchedWorkspace.Plan() != nil {
				s.tasks.workspaceMu.Unlock()
				locked = false
				return s.admitDispatchedWorkspace(ctx, t)
			}
			var wt proto.WorktreeCreateResult
			var reused bool
			var err error
			if t.dispatchedWorkspace != nil && t.dispatchedWorkspace.ExistingPath() != "" {
				wt, reused, err = s.findTaskWorktree(ctx, t)
				if err == nil && !reused {
					err = taskworkspace.Failure("resource_conflict", "admission", "", "", t.WorkspaceResolved.Path)
				}
			} else {
				wt, reused, err = s.newTaskWorktree(ctx, t)
			}
			if err != nil {
				return fmt.Errorf("%s: %w", i18n.T(s.lang(ctx), "assistant-tasks_workspace.create"), err)
			}
			if !proto.NodeAbs(wt.Path) {
				return i18n.ErrEnglish("assistant-tasks_workspace.engine_path")
			}
			t.WorkspaceResolved = &TaskWorkspaceResolved{Machine: t.Machine, Path: proto.NodeClean(wt.Path),
				Branch: firstNonEmpty(wt.Branch, t.WorkspaceResolved.Branch), WorkspaceID: string(wt.WorkspaceID), Created: !reused, Reused: reused}
			if reused && t.Workspace.Branch != "" {
				t.WorkspaceResolved.Origin = repositorywire.WorkspaceOriginBorrowedLocal
			}
			t.MachinePolicy = machineFixed
		}
	}
	t.Cwd = t.WorkspaceResolved.Path
	keep := t.Workspace.Mode != workspaceNone || t.WorkspaceResolved.Shared
	repo := t.Repo
	if t.repoOf != t.Machine+"\x00"+proto.NodeClean(t.Cwd) && (keep || t.rememberKind || t.grantSchedule != "") {
		s.resolveTaskRepo(ctx, t)
	}
	if t.Workspace.Mode != workspaceNone {
		isolated := t.Workspace.Mode == workspaceNew || t.Workspace.Mode == workspaceScratch || t.Workspace.Mode == workspaceSpace
		if owner, _ := s.taskWorkspaceOccupant(ctx, t.Machine, t.Cwd, t.TodoID, isolated); owner != nil {
			if s.shouldQueueExistingWorkspace(ctx, *t, owner) {
				return &workspaceBusyQueueError{
					machine:    s.effectiveBoardMachine(t.Machine),
					path:       t.Cwd,
					ownerID:    owner.ID,
					ownerTitle: owner.Title,
				}
			}
			return i18n.ErrEnglish("assistant-tasks_workspace.busy", i18n.Args{"id": owner.ID, "title": owner.Title, "machine": t.Machine, "path": t.Cwd})
		}
		if t.TodoID != "" {
			claim := s.effectiveBoardMachine(t.Machine) + "\x00" + s.taskDirKey(ctx, t.Machine)(t.Cwd)
			s.tasks.mu.Lock()
			if s.tasks.workspaceClaims == nil {
				s.tasks.workspaceClaims = map[string]string{}
			}
			s.tasks.workspaceClaims[claim] = t.TodoID
			s.tasks.mu.Unlock()
		}
	}
	if t.planID != "" && keep {
		return s.patchPlanTask(ctx, t.planID, t.planIndex, func(pt *PlanTask) {
			pt.Cwd, pt.Repo, pt.Workspace, pt.WorkspaceResolved = t.Cwd, t.Repo, t.Workspace, t.WorkspaceResolved
			pt.WorkspaceInferred, pt.ReservedTodoID, pt.MachinePolicy = t.WorkspaceInferred, t.ReservedTodoID, t.MachinePolicy
		})
	}
	if t.planID != "" && t.Repo != repo { // no workspace, same folder: only what its repository is came out otherwise
		return s.patchPlanTask(ctx, t.planID, t.planIndex, func(pt *PlanTask) { pt.Repo = t.Repo })
	}
	return nil
}

func (s *Service) prepareTaskWorktree(ctx context.Context, t *PlanTask, params map[string]any, out *proto.WorktreePrepare) error {
	if kind := s.taskWorktreeKind(ctx, t); kind != "" {
		params["kind"] = kind
	}
	return s.call(ctx, t.Machine, DeviceWorktreePrepare, params, out)
}

func (s *Service) findTaskWorktree(ctx context.Context, t *PlanTask) (proto.WorktreeCreateResult, bool, error) {
	branch, own := t.Workspace.Branch, false
	if branch == "" {
		branch, own = t.WorkspaceResolved.Branch, true
	}
	if branch != "" {
		var prep proto.WorktreePrepare
		err := s.prepareTaskWorktree(ctx, t, map[string]any{"cwd": t.Cwd, "branch": branch, "allow_untracked": own}, &prep)
		switch at := prep.Existing; {
		case err != nil && !own:
			return proto.WorktreeCreateResult{}, false, err
		case err != nil:
			if refused := ownCheckoutRefusal(err); refused != nil {
				return proto.WorktreeCreateResult{}, false, refused
			}
		case at != nil:
			if !proto.NodeAbs(at.Path) || at.Branch != branch {
				return proto.WorktreeCreateResult{}, false, i18n.ErrEnglish("assistant-tasks_workspace.engine_checkout")
			}
			if own && !at.InCheckouts && !spacework.PathWithin(at.Path, prep.Path) {
				return proto.WorktreeCreateResult{}, false, i18n.ErrEnglish("assistant-tasks_workspace.own_checkout_elsewhere",
					i18n.Args{"branch": branch, "path": at.Path})
			}
			if owner, _ := s.taskWorkspaceOccupant(ctx, t.Machine, at.Path, t.TodoID, true); owner != nil {
				return proto.WorktreeCreateResult{}, false, i18n.ErrEnglish("assistant-tasks_workspace.busy",
					i18n.Args{"id": owner.ID, "title": owner.Title, "machine": t.Machine, "path": at.Path})
			}
			return proto.WorktreeCreateResult{Path: at.Path, Branch: at.Branch}, true, nil
		}
	}
	return proto.WorktreeCreateResult{}, false, nil
}

func (s *Service) newTaskWorktree(ctx context.Context, t *PlanTask) (proto.WorktreeCreateResult, bool, error) {
	if wt, reused, err := s.findTaskWorktree(ctx, t); reused || err != nil {
		return wt, reused, err
	}
	kind := s.taskWorktreeKind(ctx, t)
	wt, err := s.newWorktreeOn(ctx, t.Machine, t.Cwd, t.WorkspaceResolved.Branch, kind, s.taskCheckoutOnly(ctx, t, kind))
	if t.Workspace.Branch == "" && err != nil {
		if path, taken := taskworkspace.PathTaken(err); taken {
			return wt, false, taskCheckoutRefusal{i18n.ErrEnglish("assistant-tasks_workspace.own_path_taken",
				i18n.Args{"path": path}).(*i18n.Message), err}
		}
	}
	return wt, false, err
}

func ownCheckoutRefusal(err error) error {
	var re *rpc.Error
	if !errors.As(err, &re) {
		return nil
	}
	var data struct{ Branch, Path, Owner, Files string }
	_ = json.Unmarshal(re.Data, &data)
	args := i18n.Args{"branch": data.Branch, "path": data.Path, "owner": data.Owner}
	var key string
	switch re.Code {
	case proto.CodeCheckoutDirty:
		key = "own_checkout_dirty"
		if data.Files != "" {
			key = "own_checkout_dirty_files"
			args["files"] = data.Files
		}
		message := i18n.ErrEnglish("assistant-tasks_workspace."+key, args).(*i18n.Message)
		return fmt.Errorf("%w (%s)", taskCheckoutRefusal{message, err}, data.Path)
	case proto.CodeCheckoutInUse:
		key = "own_checkout_in_use"
	case proto.CodeCheckoutChanged, proto.CodeCheckoutUnverified:
		key = "own_checkout_unverified"
	default:
		return nil
	}
	return taskCheckoutRefusal{i18n.ErrEnglish("assistant-tasks_workspace."+key, args).(*i18n.Message), err}
}

type taskCheckoutRefusal struct {
	*i18n.Message
	node error
}

func (e taskCheckoutRefusal) Unwrap() []error { return []error{e.Message, e.node} }

func (s *Service) releaseWorkspaceClaimsOnly(todoID string) []workspaceTarget {
	if todoID == "" {
		return nil
	}
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	var released []workspaceTarget
	for key, owner := range s.tasks.workspaceClaims {
		if owner == todoID {
			delete(s.tasks.workspaceClaims, key)
			if m, dir, ok := strings.Cut(key, "\x00"); ok && m != "" && dir != "" {
				released = append(released, workspaceTarget{machine: m, path: dir})
			}
		}
	}
	return released
}

func (s *Service) releaseTaskWorkspace(todoID string) {
	released := s.releaseWorkspaceClaimsOnly(todoID)
	if len(released) > 0 {
		s.drainReleasedWorkspaces(released)
	}
}

func (s *Service) previewPlanWorkspaces(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, fmt.Errorf("read-only role cannot edit task workspaces"))
		return
	}
	p, err := s.loadPlan(r.Context(), r.PathValue("id"))
	if err != nil {
		planErr(w, err)
		return
	}
	if p.State != planOpen && !hasDeferredPermissions(p) {
		planErr(w, errPlanNotOpen)
		return
	}
	var in struct {
		Tasks []PlanTask `json:"tasks"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	for i := range p.Tasks {
		if p.State == planStarted && !p.Tasks[i].PermissionDeferred {
			continue
		}
		if i < len(in.Tasks) {
			if err := applyPlanEdit(&p.Tasks[i], in.Tasks[i]); err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
		}
		if p.Tasks[i].Machine == "" {
			if p.Tasks[i].backendWorkspace() || p.Tasks[i].containerWorkspace() {
				apierr.Write(w, http.StatusBadRequest, errors.New("workspace.backend and workspace.container require an explicit machine"))
				return
			}
			p.Tasks[i].WorkspaceResolved = nil
			continue
		}
		if !s.placeTask(r.Context(), &p.Tasks[i]) {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("unknown machine %s", p.Tasks[i].Machine))
			return
		}
		if err := s.resolveTaskWorkspace(r.Context(), &p.Tasks[i]); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	apierr.WriteJSON(w, map[string]any{"plan": p})
}
