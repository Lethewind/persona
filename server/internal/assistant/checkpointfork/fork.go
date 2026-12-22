package checkpointfork

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type checkpointListResult struct {
	Checkpoints []assistantwire.CheckpointTurn `json:"checkpoints"`
}

type checkpointStartParams struct {
	Cwd             string                    `json:"cwd"`
	Prompt          string                    `json:"prompt"`
	TabName         string                    `json:"tab_name,omitempty"`
	Title           string                    `json:"title,omitempty"`
	Launcher        string                    `json:"launcher,omitempty"`
	Runtime         string                    `json:"runtime,omitempty"`
	Channel         string                    `json:"channel,omitempty"`
	Model           string                    `json:"model,omitempty"`
	Effort          string                    `json:"effort,omitempty"`
	PermissionMode  string                    `json:"permission_mode,omitempty"`
	ReadOnly        bool                      `json:"readonly,omitempty"`
	EnforceReadonly bool                      `json:"enforce_readonly,omitempty"`
	Orchestrator    *proto.OrchestratorConfig `json:"orchestrator,omitempty"`
}

type checkpointStartResult struct {
	Session proto.Session `json:"session"`
}

type checkpointStopParams struct {
	SessionID assistantwire.CheckpointForkSessionID `json:"session_id"`
}

// Fork creates a managed worktree from one turn's checkpoint (the latest when turn is 0), resolves the optional role
// through the live model roles catalog, starts a candidate session with a compact handoff and persists the record.
func (c *Component) Fork(ctx context.Context, machine, session string, in assistantwire.CheckpointForkRequest) (assistantwire.CheckpointForkResponse, error) {
	var out assistantwire.CheckpointForkResponse
	if rewind, _ := c.host.LabsOn(ctx); !rewind {
		return out, newAPIError(http.StatusConflict, "workspace_checkpoint_rewind_off", errors.New("workspace checkpoint rewind is off"))
	}
	mid := c.canonicalMachine(machine)
	sid := strings.TrimSpace(session)
	if mid == "" || sid == "" {
		return out, apiErrorf(http.StatusBadRequest, "invalid_request", "machine and session are required")
	}
	if _, forkable := c.host.Forks(ctx, mid, sid); !forkable { // the owner's own feature: no private-chat visitor's session
		return out, apiErrorf(http.StatusConflict, "visitor_session", "this session is a private-chat visitor's (or whose it is cannot be told yet), so it cannot be forked")
	}
	if in.Turn < 0 {
		return out, apiErrorf(http.StatusBadRequest, "invalid_request", "turn must be positive")
	}
	if len(in.Prompt) > maxPrompt {
		return out, apiErrorf(http.StatusBadRequest, "invalid_request", "prompt is too long")
	}
	if len(strings.TrimSpace(in.Branch)) > maxBranch {
		return out, apiErrorf(http.StatusBadRequest, "invalid_request", "branch is too long")
	}
	if len(strings.TrimSpace(in.Title)) > maxTitle {
		return out, apiErrorf(http.StatusBadRequest, "invalid_request", "title is too long")
	}
	if len(string(in.ParentTodoID)) > maxKey {
		return out, apiErrorf(http.StatusBadRequest, "invalid_request", "parent_todo_id is too long")
	}
	key := strings.TrimSpace(in.IdempotencyKey)
	if len(key) > maxKey {
		return out, apiErrorf(http.StatusBadRequest, "invalid_request", "idempotency_key is too long")
	}
	role := normalizeRole(string(in.Role))
	if string(in.Role) != "" && role == "" {
		return out, apiErrorf(http.StatusBadRequest, "invalid_role", "role must be an @handle")
	}
	if _, roles := c.host.LabsOn(ctx); role != "" && !roles {
		return out, newAPIError(http.StatusConflict, "collaboration_roles_off", errors.New("collaboration roles are off"))
	}
	if key != "" {
		if existing, err := c.lookupForkByIdempotencyKey(ctx, mid, key); err != nil {
			return out, err
		} else if existing != nil {
			return c.forkResponseWithSession(ctx, mid, *existing), nil
		}
	}
	cctx := context.WithoutCancel(ctx)
	listCtx, cancelList := context.WithTimeout(cctx, checkpointListWait)
	source, _ := c.host.Session(listCtx, mid, sid)
	var list checkpointListResult
	if err := c.host.Call(listCtx, mid, assistantwire.DeviceCheckpointList,
		assistantwire.CheckpointListRequest{SessionID: assistantwire.CheckpointForkSessionID(sid), Cwd: source.Cwd}, &list); err != nil {
		cancelList()
		return out, err
	}
	cancelList()
	turn := in.Turn
	if turn == 0 {
		for _, cp := range list.Checkpoints {
			if cp.Turn > turn {
				turn = cp.Turn
			}
		}
		if turn == 0 {
			return out, apiErrorf(http.StatusConflict, "checkpoint_not_found", "no checkpoint was captured for this session")
		}
	} else {
		found := false
		for _, cp := range list.Checkpoints {
			if cp.Turn == turn {
				found = true
				break
			}
		}
		if !found {
			return out, apiErrorf(http.StatusConflict, "checkpoint_not_found", "no checkpoint was captured for that turn")
		}
	}
	var launch RoleLaunch
	if role != "" {
		resolved, err := c.host.ResolveRoleLaunch(cctx, mid, role)
		if err != nil {
			return out, newAPIError(http.StatusConflict, "role_unresolved", fmt.Errorf("could not resolve role %s: %w", role, err))
		}
		launch = resolved
	} else if source.Launcher != "" || source.Agent != "" || source.Model != "" || source.Effort != "" || source.PermissionMode != "" {
		launch = RoleLaunch{Launcher: source.Launcher, Runtime: source.Agent, Model: source.Model, Effort: source.Effort, ReadOnly: source.PermissionMode == "plan"}
	}
	forkCtx, cancelFork := context.WithTimeout(cctx, forkCallWait)
	var nodeRes assistantwire.CheckpointForkNodeResult
	err := c.host.Call(forkCtx, mid, assistantwire.DeviceCheckpointFork, assistantwire.CheckpointForkNodeRequest{
		SessionID: assistantwire.CheckpointForkSessionID(sid), Cwd: source.Cwd, Turn: turn, Branch: strings.TrimSpace(in.Branch),
	}, &nodeRes)
	cancelFork()
	if err != nil {
		return out, err
	}
	if strings.TrimSpace(nodeRes.Path) == "" || strings.TrimSpace(nodeRes.Branch) == "" {
		return out, apiErrorf(http.StatusBadGateway, "worktree_failed", "the computer returned no fork worktree")
	}
	candidateSession := ""
	committed := false
	defer func() {
		if committed {
			return
		}
		if candidateSession != "" {
			c.stopCandidate(cctx, mid, candidateSession)
		}
		if err := c.discardWorktree(cctx, mid, nodeRes.Path, nodeRes.Branch, nodeRes.Root); err != nil {
			c.host.Logf("checkpoint fork: cleanup worktree %s: %v", nodeRes.Path, err)
		}
	}()
	sourceTitle := strings.TrimSpace(source.Title)
	if sourceTitle == "" {
		sourceTitle = sid
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = clipRunes(fmt.Sprintf("Fork · %s · turn %d", sourceTitle, turn), 80)
	}
	handoff := prompts.RenderCheckpointForkHandoff(prompts.CheckpointForkHandoff{
		SourceTitle: sourceTitle, SourceSessionID: sid, Turn: turn, Hash: nodeRes.Hash,
		WorktreePath: nodeRes.Path, Branch: nodeRes.Branch, Root: nodeRes.Root, Role: role, Prompt: strings.TrimSpace(in.Prompt),
	})
	permission := "bypassPermissions"
	if launch.ReadOnly {
		permission = "plan"
	}
	startParams := checkpointStartParams{
		Cwd: nodeRes.Path, Prompt: handoff, TabName: clipRunes(title, 60), Title: title,
		Launcher: launch.Launcher, Runtime: launch.Runtime, Channel: launch.Channel, Model: launch.Model,
		Effort: launch.Effort, PermissionMode: permission, ReadOnly: launch.ReadOnly, EnforceReadonly: launch.ReadOnly,
	}
	if launch.Orchestrator != (proto.OrchestratorConfig{}) {
		orch := launch.Orchestrator
		startParams.Orchestrator = &orch
	}
	if sl, ok := c.host.(interface {
		CheckStopLossStart(ctx context.Context, todoID, machine, launcher, model string) error
	}); ok {
		if err := sl.CheckStopLossStart(cctx, strings.TrimSpace(string(in.ParentTodoID)), mid, launch.Launcher, launch.Model); err != nil {
			return out, newAPIError(http.StatusConflict, proto.CodeStopLossBlocked, err)
		}
	}
	startCtx, cancelStart := context.WithTimeout(cctx, startWait)
	var started checkpointStartResult
	err = c.host.Call(startCtx, mid, assistantwire.DeviceSessionStart, startParams, &started)
	cancelStart()
	if err != nil {
		return out, newAPIError(http.StatusBadGateway, "session_start_failed", err)
	}
	if strings.TrimSpace(started.Session.SessionID) == "" {
		return out, apiErrorf(http.StatusBadGateway, "session_start_failed", "the computer returned no candidate session")
	}
	candidateSession = started.Session.SessionID
	now := time.Now().UTC()
	rec := assistantwire.CheckpointFork{
		ID: assistantwire.CheckpointForkID(newForkID()), MachineID: assistantwire.CheckpointForkMachineID(mid),
		SourceSessionID: assistantwire.CheckpointForkSessionID(sid), SourceTurn: turn,
		CandidateSessionID: assistantwire.CheckpointForkSessionID(candidateSession), WorktreePath: nodeRes.Path,
		Branch: nodeRes.Branch, Root: nodeRes.Root, Title: title, ParentTodoID: assistantwire.CheckpointForkTodoID(strings.TrimSpace(string(in.ParentTodoID))),
		State: assistantwire.CheckpointForkActive, Role: assistantwire.CollaborationRoleSlug(role), Launcher: launch.Launcher,
		Runtime: launch.Runtime, Channel: launch.Channel, Model: launch.Model, Effort: launch.Effort,
		ReadOnly: launch.ReadOnly, IdempotencyKey: key, CreatedAt: now, UpdatedAt: now,
	}
	saved, err := c.putFork(cctx, rec, 0)
	if err != nil {
		if key != "" {
			if existing, lookupErr := c.lookupForkByIdempotencyKey(cctx, mid, key); lookupErr == nil && existing != nil {
				// The deferred cleanup stops this losing candidate and removes its worktree; point the caller at the
				// winner's record and session instead.
				return c.forkResponseWithSession(cctx, mid, *existing), nil
			}
		}
		return out, err
	}
	committed = true
	return assistantwire.CheckpointForkResponse{Fork: *saved, Session: started.Session}, nil
}

// forkResponseWithSession returns a persisted fork record with its candidate session when the host still knows it.
func (c *Component) forkResponseWithSession(ctx context.Context, mid string, rec assistantwire.CheckpointFork) assistantwire.CheckpointForkResponse {
	out := assistantwire.CheckpointForkResponse{Fork: rec}
	if row, ok := c.host.Session(ctx, mid, string(rec.CandidateSessionID)); ok {
		out.Session = row
	}
	return out
}

// Resolve adopts or discards a candidate. Adopt may link the candidate to a parent to-do and, with
// discard_siblings, stop and clean up the other active candidates forked from the same checkpoint. Both actions claim
// the candidate record before any side effect so concurrent resolutions cannot delete work an adoption retained.
func (c *Component) Resolve(ctx context.Context, machine, session string, in assistantwire.CheckpointForkResolveRequest) (assistantwire.CheckpointForkResolveResponse, error) {
	var out assistantwire.CheckpointForkResolveResponse
	if rewind, _ := c.host.LabsOn(ctx); !rewind {
		return out, newAPIError(http.StatusConflict, "workspace_checkpoint_rewind_off", errors.New("workspace checkpoint rewind is off"))
	}
	if !in.Action.Valid() {
		return out, apiErrorf(http.StatusBadRequest, "invalid_action", "action must be adopt or discard")
	}
	mid := c.canonicalMachine(machine)
	sid := strings.TrimSpace(session)
	var rec *assistantwire.CheckpointFork
	var err error
	if forkID := strings.TrimSpace(string(in.ForkID)); forkID != "" {
		rec, err = c.lookupFork(ctx, forkID)
		if err != nil {
			return out, err
		}
		if rec != nil && mid != "" && string(rec.MachineID) != mid {
			rec = nil
		}
		if rec == nil {
			return out, apiErrorf(http.StatusNotFound, "checkpoint_fork_not_found", "no fork record with that id")
		}
	} else {
		if mid == "" || sid == "" {
			return out, apiErrorf(http.StatusBadRequest, "invalid_request", "fork_id or candidate session_id is required")
		}
		rec, err = c.lookupForkByCandidate(ctx, mid, sid)
		if err != nil {
			return out, err
		}
		if rec == nil {
			return out, apiErrorf(http.StatusNotFound, "checkpoint_fork_not_found", "this session is not a checkpoint fork candidate")
		}
	}
	cctx := context.WithoutCancel(ctx)
	now := time.Now().UTC()
	for attempt := 0; attempt < 2; attempt++ {
		switch in.Action {
		case assistantwire.CheckpointForkResolveAdopt:
			if rec.State == assistantwire.CheckpointForkDiscarded {
				return out, newAPIError(http.StatusConflict, "fork_already_discarded", errors.New("the candidate was already discarded"))
			}
			if rec.State == assistantwire.CheckpointForkAdopted {
				out.Fork = *rec
				if rec.ParentTodoID != "" {
					out.LinkedTodoID = rec.ParentTodoID
				}
				return out, nil
			}
		case assistantwire.CheckpointForkResolveDiscard:
			if rec.State == assistantwire.CheckpointForkDiscarded {
				out.Fork = *rec
				return out, nil
			}
			if rec.State == assistantwire.CheckpointForkAdopted {
				return out, newAPIError(http.StatusConflict, "fork_already_adopted", errors.New("the candidate was already adopted"))
			}
		default:
			return out, apiErrorf(http.StatusBadRequest, "invalid_action", "action must be adopt or discard")
		}
		claimed, token, err := c.claimResolution(cctx, string(rec.ID), rec.Revision, now)
		if err != nil {
			if !isResolutionConflict(err) {
				return out, err
			}
			fresh, lookupErr := c.lookupFork(cctx, string(rec.ID))
			if lookupErr != nil {
				return out, lookupErr
			}
			if fresh == nil {
				return out, apiErrorf(http.StatusNotFound, "checkpoint_fork_not_found", "no fork record with that id")
			}
			rec = fresh
			continue
		}
		if in.Action == assistantwire.CheckpointForkResolveAdopt {
			next := *claimed
			parentTodo := strings.TrimSpace(string(in.ParentTodoID))
			if parentTodo == "" {
				parentTodo = string(claimed.ParentTodoID)
			}
			if parentTodo != "" {
				if err := c.host.LinkTodoAgent(cctx, parentTodo, string(claimed.MachineID), string(claimed.CandidateSessionID), claimed.Title, claimed.WorktreePath, claimed.Runtime); err != nil {
					c.releaseResolution(cctx, *claimed, token)
					return out, newAPIError(http.StatusConflict, "todo_unavailable", err)
				}
				next.ParentTodoID = assistantwire.CheckpointForkTodoID(parentTodo)
				out.LinkedTodoID = next.ParentTodoID
			}
			next.State = assistantwire.CheckpointForkAdopted
			next.UpdatedAt = now
			saved, err := c.putFork(cctx, next, claimed.Revision)
			if err != nil {
				if isResolutionConflict(err) {
					if fresh, lookupErr := c.lookupFork(cctx, string(claimed.ID)); lookupErr == nil && fresh != nil && fresh.State == assistantwire.CheckpointForkAdopted {
						saved = fresh
						if fresh.ParentTodoID != "" {
							out.LinkedTodoID = fresh.ParentTodoID
						}
					} else {
						return out, err
					}
				} else {
					return out, err
				}
			}
			out.Fork = *saved
			if in.DiscardSiblings {
				siblings, err := c.listForksBySource(cctx, string(saved.MachineID), string(saved.SourceSessionID), saved.SourceTurn)
				if err != nil {
					c.host.Logf("checkpoint fork: list siblings: %v", err)
				}
				for i := range siblings {
					sib := siblings[i]
					if sib.ID == saved.ID || sib.State != assistantwire.CheckpointForkActive {
						continue
					}
					discarded, ok := c.discardSibling(cctx, sib, now)
					if ok {
						out.Discarded = append(out.Discarded, discarded)
					}
				}
			}
			return out, nil
		}
		c.stopCandidate(cctx, string(claimed.MachineID), string(claimed.CandidateSessionID))
		if err := c.discardWorktree(cctx, string(claimed.MachineID), claimed.WorktreePath, claimed.Branch, claimed.Root); err != nil {
			c.releaseResolution(cctx, *claimed, token)
			return out, err
		}
		next := *claimed
		next.State = assistantwire.CheckpointForkDiscarded
		next.UpdatedAt = now
		saved, err := c.putFork(cctx, next, claimed.Revision)
		if err != nil {
			if isResolutionConflict(err) {
				if fresh, lookupErr := c.lookupFork(cctx, string(claimed.ID)); lookupErr == nil && fresh != nil {
					switch fresh.State {
					case assistantwire.CheckpointForkDiscarded:
						out.Fork = *fresh
						return out, nil
					case assistantwire.CheckpointForkAdopted:
						return out, newAPIError(http.StatusConflict, "fork_already_adopted", errors.New("the candidate was already adopted"))
					}
				}
			}
			return out, err
		}
		out.Fork = *saved
		return out, nil
	}
	return out, newAPIError(http.StatusConflict, "checkpoint_fork_conflict", errors.New("the candidate is already being resolved"))
}

func (c *Component) discardSibling(ctx context.Context, sib assistantwire.CheckpointFork, now time.Time) (assistantwire.CheckpointFork, bool) {
	claimed, token, err := c.claimResolution(ctx, string(sib.ID), sib.Revision, now)
	if err != nil {
		c.host.Logf("checkpoint fork: claim sibling %s: %v", shortID(string(sib.ID)), err)
		return assistantwire.CheckpointFork{}, false
	}
	c.stopCandidate(ctx, string(claimed.MachineID), string(claimed.CandidateSessionID))
	if err := c.discardWorktree(ctx, string(claimed.MachineID), claimed.WorktreePath, claimed.Branch, claimed.Root); err != nil {
		c.releaseResolution(ctx, *claimed, token)
		c.host.Logf("checkpoint fork: discard sibling %s: %v", shortID(string(claimed.ID)), err)
		return assistantwire.CheckpointFork{}, false
	}
	next := *claimed
	next.State = assistantwire.CheckpointForkDiscarded
	next.UpdatedAt = now
	saved, err := c.putFork(ctx, next, claimed.Revision)
	if err != nil {
		if isResolutionConflict(err) {
			if fresh, lookupErr := c.lookupFork(ctx, string(claimed.ID)); lookupErr == nil && fresh != nil && fresh.State == assistantwire.CheckpointForkDiscarded {
				return *fresh, true
			}
		}
		c.host.Logf("checkpoint fork: mark sibling %s discarded: %v", shortID(string(claimed.ID)), err)
		return assistantwire.CheckpointFork{}, false
	}
	return *saved, true
}

// GetForSession returns the fork candidate record whose candidate session is session, or nil when none.
func (c *Component) GetForSession(ctx context.Context, machine, session string) (*assistantwire.CheckpointFork, error) {
	mid := c.canonicalMachine(machine)
	sid := strings.TrimSpace(session)
	if mid == "" || sid == "" {
		return nil, nil
	}
	return c.lookupForkByCandidate(ctx, mid, sid)
}

func (c *Component) stopCandidate(ctx context.Context, machine, session string) {
	if strings.TrimSpace(machine) == "" || strings.TrimSpace(session) == "" {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopWait)
	defer cancel()
	if err := c.host.Call(cctx, machine, assistantwire.DeviceSessionStop,
		checkpointStopParams{SessionID: assistantwire.CheckpointForkSessionID(session)}, nil); err != nil {
		c.host.Logf("checkpoint fork: stop candidate %s on %s: %v", shortID(session), machine, err)
	}
}

func (c *Component) discardWorktree(ctx context.Context, machine, path, branch, root string) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), forkCallWait)
	defer cancel()
	var res assistantwire.CheckpointDiscardNodeResult
	return c.host.Call(cctx, machine, assistantwire.DeviceCheckpointDiscard,
		assistantwire.CheckpointDiscardNodeRequest{Path: path, Branch: branch, Root: root}, &res)
}

func normalizeRole(raw string) string {
	role := strings.ToLower(strings.TrimSpace(raw))
	role = strings.TrimPrefix(role, "@")
	if len(role) == 0 || len(role) > 32 || role[0] < 'a' || role[0] > 'z' {
		return ""
	}
	for i := 1; i < len(role); i++ {
		c := role[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return ""
		}
	}
	return "@" + role
}

func newForkID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("fork_%x", time.Now().UnixNano())
	}
	return "fork_" + hex.EncodeToString(b[:])
}

func shortID(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:12]
}

func clipRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return strings.TrimRight(string(runes[:max]), " ")
}
