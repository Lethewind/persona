package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/taskworkspace/local/managedworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

type journal struct {
	taskworkspace.Record
	Identities       map[string]string `json:"identities"`
	Tombstones       []string          `json:"tombstones"`
	InFlight         bool              `json:"in_flight"`
	LocalGitIdentity string            `json:"local_git_identity,omitempty"`
	// Shared stores are attested separately from paths owned by this workspace.
	SharedGitIdentities  map[string]string           `json:"shared_git_identities,omitempty"`
	LastGitStderrSummary string                      `json:"last_git_stderr_summary,omitempty"`
	StorageAttempt       int64                       `json:"storage_attempt,omitempty"`
	StorageRemovals      []repository.StorageRemoval `json:"last_storage_removals,omitempty"`
}
type Executor struct {
	n                    *Service
	journal              journal
	path                 string
	locks                []*os.File
	mirrorRepos          []string
	mirrorTTLSeconds     int
	mirrorCacheOnlyRepos []string
	mirrorSyncResults    []repository.MirrorInfo
	coldFetchTimeout     time.Duration
}

func WriteReceipt(path string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".receipt-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(raw)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err == nil {
		err = SyncDir(filepath.Dir(path))
	}
	return err
}
func (e *Executor) save() error {
	e.journal.Revision++
	return WriteReceipt(e.path, &e.journal)
}
func (e *Executor) fail(code, stage, repo, path string) taskworkspace.Record {
	p := taskworkspace.Failure(code, stage, e.journal.OperationID, repo, path)
	e.journal.Error = p
	if e.journal.State != "cancelled" && e.journal.State != "removed" {
		e.journal.State = "failed"
	}
	for i := range e.journal.Repositories {
		if e.journal.Repositories[i].RepoID == repo {
			e.journal.Repositories[i].Error = p
		}
	}
	return e.journal.Record
}
func (e *Executor) owned(path string) bool {
	id, err := FileID(path)
	return err == nil && e.journal.Identities[path] != "" && id == e.journal.Identities[path] && managedworkspace.NoLinks(path) == nil
}
func (e *Executor) ownershipProblem(path string) string {
	if e.owned(path) {
		return ""
	}
	if e.journal.Identities[path] != "" && managedworkspace.NoLinks(filepath.Dir(path)) == nil {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return "workspace_drift"
		}
	}
	return "identity_mismatch"
}
func (e *Executor) claimDir(path string) error {
	if e.owned(path) {
		return nil
	}
	if managedworkspace.NoLinks(path) != nil {
		return errors.New("invalid path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err := os.Mkdir(path, 0700); err != nil {
		return err
	}
	id, err := FileID(path)
	if err != nil {
		return err
	}
	e.journal.Identities[path] = id
	return e.save()
}

// Each command is bounded, noninteractive, and stores no raw stderr or URL in an
// error; bounded, credential-scrubbed stderr is written only to the node log on
// failure. The inherited locks outlive a crashed node while Git is still running.
func (e *Executor) git(ctx context.Context, dir string, args ...string) (string, error) {
	return e.gitWithTimeout(ctx, taskworkspace.GitTimeout, dir, args...)
}

func (e *Executor) gitWithTimeout(ctx context.Context, timeout time.Duration, dir string, args ...string) (string, error) {
	e.journal.InFlight = true
	if err := e.save(); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := e.workspaceGitCommand(ctx, dir, args...)
	var out managedworkspace.GitOutput
	stderr := osproc.NewBoundedOutput(0, managedworkspace.GitStderrTail)
	cmd.Stdout = &out
	cmd.Stderr = stderr
	err, inFlight := runWorkspaceGit(cmd, len(args) != 0 && args[0] == "fetch")
	timedOut := err != nil && ctx.Err() != nil
	if timedOut {
		err = ctx.Err()
	}
	if err != nil {
		e.journal.LastGitStderrSummary = managedworkspace.GitFailureSummary(stderr.String(), timedOut)
		if e.n != nil {
			e.n.logGitFailure("task workspace", args, e.journal.WorkspaceID, e.journal.OperationID, ctx.Err(), err, stderr.String())
		}
	}
	e.journal.InFlight = inFlight
	if saveErr := e.save(); saveErr != nil {
		return "", saveErr
	}
	if out.Overflowed() {
		if err == nil {
			err = errors.New("output limit")
		}
		return "", err
	}
	return strings.TrimSpace(out.String()), err
}

func (e *Executor) workspaceGitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "--no-pager", "-c", "core.hooksPath=" + filepath.Join(filepath.Dir(e.path), "hooks"), "-c", "core.quotepath=off", "-c", "core.fsmonitor=false", "-c", "gc.auto=0"}, args...)...)
	cmd.Env = taskworkspace.GitEnv(os.Environ())
	if e.journal.LocalGitIdentity != "" {
		cmd.Env = append(cmd.Env, "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
	}
	cmd.WaitDelay = time.Second
	stopGitTransportOnCancel(cmd, args)
	workspaceInheritLocks(cmd, e.locks)
	return cmd
}

const (
	workspaceStderrCaptureLimit = 4 << 10
	workspaceStderrLogLimit     = 512
)

type workspaceStderr struct {
	buf   []byte
	limit int
}

func (b *workspaceStderr) Write(p []byte) (int, error) {
	n := len(p)
	if b.limit <= 0 {
		return n, nil
	}
	if len(p) >= b.limit {
		b.buf = append(b.buf[:0], p[len(p)-b.limit:]...)
		return n, nil
	}
	if overflow := len(b.buf) + len(p) - b.limit; overflow > 0 {
		copy(b.buf, b.buf[overflow:])
		b.buf = b.buf[:len(b.buf)-overflow]
	}
	b.buf = append(b.buf, p...)
	return n, nil
}

func (b *workspaceStderr) String() string {
	return string(b.buf)
}

func workspaceGitSubcommand(args []string) string {
	sub := GitSubcommand(args)
	if sub == "" {
		return "command"
	}
	if sub == "worktree" && len(args) > 1 && !strings.HasPrefix(args[1], "-") {
		return "worktree " + args[1]
	}
	return sub
}

func scrubGitStderrURLUserinfo(s string) string {
	var out strings.Builder
	for {
		idx := strings.Index(s, "://")
		if idx < 0 {
			out.WriteString(s)
			return out.String()
		}
		out.WriteString(s[:idx+3])
		s = s[idx+3:]
		end := strings.IndexAny(s, "/?# \t\r\n'\"()[]<>")
		if end < 0 {
			end = len(s)
		}
		authority := s[:end]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			out.WriteString("<redacted>@")
			out.WriteString(authority[at+1:])
		} else {
			out.WriteString(authority)
		}
		s = s[end:]
	}
}

func sanitizeGitStderr(raw string) string {
	scrubbed := scrubGitStderrURLUserinfo(raw)
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, scrubbed)
	collapsed := strings.Join(strings.Fields(cleaned), " ")
	runes := []rune(collapsed)
	if len(runes) > workspaceStderrLogLimit {
		return "..." + string(runes[len(runes)-(workspaceStderrLogLimit-3):])
	}
	return collapsed
}

func (n *Service) logGitFailure(scope string, args []string, workspaceID, opID string, ctxErr, err error, rawStderr string) {
	cause := err
	if errors.Is(ctxErr, context.DeadlineExceeded) {
		cause = ctxErr
	}
	subcmd := workspaceGitSubcommand(args)
	detail := sanitizeGitStderr(rawStderr)
	if workspaceID != "" || opID != "" {
		if detail != "" {
			n.logf("%s: git %s failed (workspace=%s op=%s): %v: %s", scope, subcmd, workspaceID, opID, cause, detail)
		} else {
			n.logf("%s: git %s failed (workspace=%s op=%s): %v", scope, subcmd, workspaceID, opID, cause)
		}
		return
	}
	if detail != "" {
		n.logf("%s: git %s failed: %v: %s", scope, subcmd, cause, detail)
	} else {
		n.logf("%s: git %s failed: %v", scope, subcmd, cause)
	}
}

func runWorkspaceGit(cmd *exec.Cmd, fetch bool) (err error, inFlight bool) {
	if !fetch || !workspaceLockSurvivesCommand {
		return cmd.Run(), false
	}
	// Wait reaps Git itself. A failed fetch can leave a child holding the
	// inherited locks even after its stdout and stderr pipes have closed.
	reader, writer, err := os.Pipe()
	if err != nil {
		err = cmd.Run()
		return err, err != nil
	}
	defer reader.Close()
	cmd.ExtraFiles = append(cmd.ExtraFiles, writer)
	err = cmd.Run()
	writer.Close()
	if err == nil {
		return nil, false
	}
	// EOF proves the last inherited writer closed. On an ambiguous exit,
	// keep the receipt in flight and let a later lock acquisition reconcile it.
	if reader.SetReadDeadline(time.Now().Add(time.Second)) != nil {
		return err, true
	}
	var b [1]byte
	_, readErr := reader.Read(b[:])
	return err, readErr != io.EOF
}

func stopGitTransportOnCancel(cmd *exec.Cmd, args []string) {
	if len(args) == 0 || args[0] != "fetch" && args[0] != "ls-remote" {
		return
	}
	// Stop the transport helper and pack writer before returning the slot.
	cmd.SysProcAttr = osproc.GroupAttr()
	cmd.Cancel = func() error {
		if err := osproc.StopGroup(cmd.Process.Pid, true); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
}

// Under both resource locks, only an absent root and an unused private store
// prove there is nothing to remove. Unknown entries may belong to a lost receipt.
func (e *Executor) hasNoResources(root string) bool {
	if len(e.journal.Identities) != 0 || len(e.journal.Repositories) != 0 || len(e.journal.Uses) != 0 {
		return false
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	storage := filepath.Dir(e.path)
	entries, err := os.ReadDir(storage)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "receipt.json":
			if !entry.Type().IsRegular() {
				return false
			}
		case "hooks":
			if !entry.IsDir() {
				return false
			}
			hooks, err := os.ReadDir(filepath.Join(storage, "hooks"))
			if err != nil || len(hooks) != 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (n *Service) Execute(ctx context.Context, method string, raw, start json.RawMessage) (any, error) {
	if method == devicewire.MethodStartBackendSession && len(start) == 0 {
		return nil, errors.New("unknown workspace method")
	}
	var req taskworkspace.Request
	if json.Unmarshal(raw, &req) != nil || !taskworkspace.ValidRequest(req) {
		return taskworkspace.Record{Error: taskworkspace.Failure("invalid_input", "validation", req.OperationID, "", "")}, nil
	}
	manualReclaim := method == taskworkspace.ReclaimSelectedMethod || method == taskworkspace.ReclaimPreviewMethod
	if (manualReclaim || method == taskworkspace.ReclaimMethod) && (req.Reclaim == nil || req.Force || req.DeleteBranch ||
		!n.SafeWorkspaceReclaim() || method != taskworkspace.ReclaimPreviewMethod && req.Reclaim.Attempt <= 0 ||
		manualReclaim && (len(req.Reclaim.Targets) > proto.StorageInventoryLimit ||
			len(req.Reclaim.Targets) == 0 && !(method == taskworkspace.ReclaimSelectedMethod && req.Reclaim.Abort)) ||
		!manualReclaim && len(req.Reclaim.Targets) != 0) {
		return taskworkspace.Record{Error: taskworkspace.Failure("unsupported", "reclaim", req.OperationID, "", req.Plan.RootPath)}, nil
	}
	// A digest detects accidental changes; re-resolve on the target to validate
	// paths and templates rather than trusting a caller-computed digest.
	preview := n.resolveRequestedWorkspacePlan(req.Plan)
	if preview.Plan == nil || preview.Plan.Digest != req.Plan.Digest {
		return taskworkspace.Record{Error: taskworkspace.Failure("invalid_path", "validation", req.OperationID, "", req.Plan.RootPath)}, nil
	}
	if problem := n.workspacePlanPathProblem(preview.Plan); problem != nil {
		return taskworkspace.Record{Error: taskworkspace.Failure(problem.Code, "validation", req.OperationID, problem.RepoID, req.Plan.RootPath)}, nil
	}
	for _, source := range req.Plan.Source.Repositories.Repositories {
		// An existing receipt must remain inspectable and cleanable if the source
		// checkout disappears. The local store is attested before any Git use.
		if source.Local != nil {
			continue
		}
		if !n.RepositorySourceAllowed(source.SourceSnapshot.Identity, source.SourceSnapshot.CloneURL) {
			return taskworkspace.Record{Error: taskworkspace.Failure("source_invalid", "validation", req.OperationID, source.RepoID, "")}, nil
		}
	}
	control, err := n.ControlDir("task-workspaces")
	if err != nil {
		var problem *taskworkspace.Problem
		if errors.As(err, &problem) {
			return taskworkspace.Record{Error: taskworkspace.Failure(problem.Code, "validation", req.OperationID, "", req.Plan.RootPath)}, nil
		}
		return nil, err
	}
	if err := os.MkdirAll(control, 0700); err != nil {
		return nil, err
	}
	keys := []string{"workspace-" + taskworkspace.Hash(req.WorkspaceID), "root-" + taskworkspace.Hash(req.Plan.RootPath)}
	e := &Executor{
		n: n, mirrorRepos: req.MirrorRepos, mirrorTTLSeconds: req.MirrorTTLSeconds,
		mirrorCacheOnlyRepos: req.MirrorCacheOnlyRepos,
	}
	defer func() {
		for _, f := range e.locks {
			f.Close()
		}
	}()
	for _, key := range keys {
		f, err := link.LockFileHandle(filepath.Join(control, key+".lock"), false)
		if err != nil {
			if errors.Is(err, link.ErrLocked) {
				return taskworkspace.Record{WorkspaceID: req.WorkspaceID, OperationID: req.OperationID, State: "preparing", Error: taskworkspace.Failure("operation_busy", method, req.OperationID, "", req.Plan.RootPath)}, nil
			}
			return nil, err
		}
		e.locks = append(e.locks, f)
	}
	storage := filepath.Join(control, taskworkspace.Hash(req.WorkspaceID))
	if managedworkspace.NoLinks(filepath.Join(storage, "hooks")) != nil {
		return nil, errors.New("workspace storage unavailable")
	}
	if err := os.MkdirAll(filepath.Join(storage, "hooks"), 0700); err != nil {
		return nil, err
	}
	e.path = filepath.Join(storage, "receipt.json")
	if managedworkspace.NoLinks(e.path) != nil {
		return nil, errors.New("workspace receipt unavailable")
	}
	data, err := os.ReadFile(e.path)
	if err == nil {
		err = json.Unmarshal(data, &e.journal)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("workspace receipt unavailable")
	}
	if errors.Is(err, os.ErrNotExist) {
		state := "preparing"
		switch method {
		case "prepare":
		case "cancel", "cleanup":
			if !e.hasNoResources(req.Plan.RootPath) {
				return taskworkspace.Record{Error: taskworkspace.Failure("operation_unknown", method, req.OperationID, "", req.Plan.RootPath)}, nil
			}
			state = "cancelled"
			if method == "cleanup" {
				state = "removed"
			}
		default:
			return taskworkspace.Record{Error: taskworkspace.Failure("not_found", method, req.OperationID, "", req.Plan.RootPath)}, nil
		}
		e.journal = journal{Record: taskworkspace.Record{SchemaVersion: 1, WorkspaceID: req.WorkspaceID, OperationID: req.OperationID, NodeOperationID: req.OperationID, PreviousOperationID: req.PreviousOperationID, Plan: req.Plan, InputDigest: taskworkspace.InputKey(req.Plan), State: state, Repositories: []taskworkspace.Instance{}, Uses: []string{}}, Identities: map[string]string{}, Tombstones: []string{}}
		if state == "removed" {
			e.journal.Cleanup = &taskworkspace.CleanupResult{Removed: true, RetainedPaths: []string{}}
		}
		if err = e.save(); err != nil {
			return nil, err
		}
		if state != "preparing" {
			return e.journal.Record, nil
		}
	}
	j := &e.journal
	j.NodeOperationID = j.OperationID
	if j.Plan.Source.Manager != req.Plan.Source.Manager || j.Plan.Source.TodoID != req.Plan.Source.TodoID || j.Plan.Source.MachineID != req.Plan.Source.MachineID || j.WorkspaceID != req.WorkspaceID {
		return taskworkspace.Record{Error: taskworkspace.Failure("identity_mismatch", method, req.OperationID, "", req.Plan.RootPath)}, nil
	}
	if slices.Contains(j.Tombstones, req.OperationID) {
		return taskworkspace.Record{WorkspaceID: req.WorkspaceID, OperationID: req.OperationID, State: "cancelled", Error: taskworkspace.Failure("operation_conflict", method, req.OperationID, "", req.Plan.RootPath)}, nil
	}
	if j.InFlight {
		if !workspaceLockSurvivesCommand {
			return e.fail("operation_unknown", method, "", j.Plan.RootPath), nil
		}
		// Acquiring both inherited locks proves the previous command no longer owns
		// them. Effects are reconciled below, never undone or blindly overwritten.
		j.InFlight = false
		if method != "inspect" && method != taskworkspace.ReclaimPreviewMethod {
			if err = e.save(); err != nil {
				return nil, err
			}
		}
	}
	if j.OperationID != req.OperationID {
		if method != "prepare" || req.PreviousOperationID != j.OperationID || j.State != "cancelled" || len(j.Uses) > 0 {
			return e.conflict(req, "operation_conflict", method), nil
		}
		if err = e.adopt(ctx, req); err != nil {
			return e.conflict(req, "resource_conflict", method), nil
		}
	}
	if j.InputDigest != taskworkspace.InputKey(req.Plan) {
		return e.fail("operation_conflict", method, "", j.Plan.RootPath), nil
	}
	j.Error = nil
	switch method {
	case taskworkspace.ReclaimMethod:
		reclaimCtx, cancel := context.WithTimeout(ctx, taskworkspace.RPCTimeout-time.Minute)
		defer cancel()
		return e.reclaim(reclaimCtx, *req.Reclaim)
	case taskworkspace.ReclaimPreviewMethod, taskworkspace.ReclaimSelectedMethod:
		budget := 4 * time.Second
		if method == taskworkspace.ReclaimSelectedMethod {
			budget = 25 * time.Second
		}
		reclaimCtx, cancel := context.WithTimeout(ctx, budget)
		defer cancel()
		if method == taskworkspace.ReclaimPreviewMethod {
			return e.previewStorageReclaim(reclaimCtx, *req.Reclaim), nil
		}
		return e.reclaimStorageSelection(reclaimCtx, *req.Reclaim)
	case devicewire.MethodStartBackendSession:
		return e.startSession(ctx, req, start)
	case "inspect":
		if j.Launch != nil && j.Launch.SessionID == "" && (j.Launch.ExpectedSessionID != "" || j.Launch.TaskDispatch && e.owned(j.Plan.RootPath)) {
			e.ObservedLaunch(ctx)
		}
		if j.State == "ready" || req.CheckIdle {
			if code := e.ownershipProblem(j.Plan.RootPath); code != "" {
				j.Error = taskworkspace.Failure(code, method, j.OperationID, "", j.Plan.RootPath)
				return j.Record, nil
			}
		}
		for i := range j.Repositories {
			r := &j.Repositories[i]
			if r.State == "materializing" && e.checkRegistration(ctx, r) == "" {
				if id, err := FileID(r.Path); err == nil {
					j.Identities[r.Path] = id
					r.State = "ready"
				}
			}
			if r.State == "ready" && !r.Removed {
				if code := e.inspect(ctx, r); code != "" {
					r.Error = taskworkspace.Failure(code, "inspect", j.OperationID, r.RepoID, r.Path)
					j.Error = r.Error
				}
			}
		}
		result := j.Record
		if req.CheckIdle && result.Error == nil {
			result.Error = e.inspectIdleWorkspace(ctx)
			result.IdleChecked = result.Error == nil
		}
		return result, nil
	case "prepare":
		if j.State == "removed" || j.State == "cancelled" {
			return j.Record, nil
		}
		if j.Cleanup != nil {
			return e.fail("resource_conflict", "prepare", "", j.Plan.RootPath), nil
		}
		// The node RPC context may have no deadline. Bound preparation,
		// including time queued for network Git, with the shared RPC budget.
		prepareCtx, cancel := context.WithTimeout(ctx, req.PrepareTimeout())
		defer cancel()
		result := e.prepare(prepareCtx)
		if err = e.save(); err != nil {
			return nil, err
		}
		result.MirrorSyncResults = e.mirrorSyncResults
		return result, nil
	case "cancel":
		if j.State != "removed" {
			j.State = "cancelled"
		}
	case "acquire":
		if strings.HasPrefix(req.UseID, "launch_") {
			if i := slices.IndexFunc(j.Uses, func(other string) bool { return strings.HasPrefix(other, "launch_") && other != req.UseID }); i >= 0 {
				rec := e.conflict(req, "worktree_in_use", method)
				rec.Error.WithReason(fmt.Errorf("workspace %s already has active launch use %s", j.Plan.RootPath, j.Uses[i]))
				return rec, nil
			}
		}
		if j.State != "ready" || j.Cleanup != nil || !workspacenaming.ValidOperationID(req.UseID) {
			return e.fail("not_ready", method, "", j.Plan.RootPath), nil
		}
		if code := e.ownershipProblem(j.Plan.RootPath); code != "" {
			return e.fail(code, method, "", j.Plan.RootPath), nil
		}
		for i := range j.Repositories {
			if code := e.inspect(ctx, &j.Repositories[i]); code != "" {
				return e.fail(code, method, j.Repositories[i].RepoID, j.Repositories[i].Path), nil
			}
		}
		if !slices.Contains(j.Uses, req.UseID) {
			j.Uses = append(j.Uses, req.UseID)
		}
	case "release":
		if j.Launch != nil && j.Launch.UseID == req.UseID {
			if !e.launchStopped(ctx) {
				rec := e.conflict(req, "worktree_in_use", "release")
				owner := j.Launch.SessionID
				if owner == "" {
					owner = j.Launch.ExpectedSessionID
				}
				if owner != "" {
					rec.Error.WithReason(fmt.Errorf("agent %s still holds workspace %s", owner, j.Plan.RootPath))
				} else {
					rec.Error.WithReason(fmt.Errorf("launch use %s still holds workspace %s", j.Launch.UseID, j.Plan.RootPath))
				}
				return rec, nil
			}
			j.Launch = nil
		}
		j.Uses = slices.DeleteFunc(j.Uses, func(id string) bool { return id == req.UseID })
	case "cleanup":
		result := e.cleanup(ctx, req)
		if err = e.save(); err != nil {
			return nil, err
		}
		return result, nil
	default:
		return nil, errors.New("unsupported task workspace method")
	}
	if err = e.save(); err != nil {
		return nil, err
	}
	return j.Record, nil
}

// inspectIdleWorkspace checks for owners outside the managed launch receipt
// and for files outside the repositories that Git inspection covers.
func (e *Executor) inspectIdleWorkspace(ctx context.Context) *taskworkspace.Problem {
	if problem := e.InspectWorkspaceOccupancy(ctx); problem != nil {
		return problem
	}
	return e.inspectWorkspaceContainer()
}

func (e *Executor) InspectWorkspaceOccupancy(ctx context.Context) *taskworkspace.Problem {
	return e.inspectOccupancy(ctx, false)
}

func (e *Executor) inspectOccupancy(ctx context.Context, reconcile bool) *taskworkspace.Problem {
	j := &e.journal
	root := j.Plan.RootPath
	// A closed task can still have a cached agent row. Refresh before
	// deciding whether it owns the checkout during reconciliation.
	if id, cwd, ok := e.n.host.AgentRunningIn(root); ok && !reconcile {
		return taskworkspace.FailureReason("worktree_in_use", "inspect", j.OperationID, "", root,
			fmt.Errorf("agent %s is still running in %s", id, cwd))
	}
	if e.n.host.Refresh(ctx) != nil {
		return taskworkspace.Failure("operation_unknown", "inspect", j.OperationID, "", root)
	}
	if id, cwd, ok := e.n.host.AgentRunningIn(root); ok {
		return taskworkspace.FailureReason("worktree_in_use", "inspect", j.OperationID, "", root,
			fmt.Errorf("agent %s is still running in %s", id, cwd))
	}
	physicalRoot := realPath(root)
	for _, row := range e.n.host.RuntimeSessions() {
		if row.Cwd != "" && Within(realPath(filepath.Clean(row.Cwd)), physicalRoot) &&
			(row.Starting || row.Status != proto.StatusOffline || !row.Archived && row.StartError == "") {
			// A stopped runtime row can outlive its lease. A stale snapshot
			// alone cannot override a live or starting session.
			if reconcile && !row.Starting && row.SessionID != "" &&
				(row.Status == proto.StatusInterrupted || row.Status == proto.StatusOffline ||
					row.Status == proto.StatusIdle || row.Status == proto.StatusDone) &&
				e.n.host.LaunchStopped(ctx, root, row.SessionID, false) {
				continue
			}
			return taskworkspace.FailureReason("worktree_in_use", "inspect", j.OperationID, "", root,
				fmt.Errorf("session %s is still active in %s", row.SessionID, row.Cwd))
		}
	}
	return nil
}

func (e *Executor) inspectWorkspaceContainer() *taskworkspace.Problem {
	j := &e.journal
	root := j.Plan.RootPath
	if slices.ContainsFunc(j.Plan.Repositories, func(repo workspacenaming.RepositoryPlan) bool { return repo.AbsolutePath == root }) {
		return nil
	}
	dir, err := os.Open(root)
	if err != nil {
		return taskworkspace.Failure("inspection_failed", "inspect", j.OperationID, "", root)
	}
	defer dir.Close()
	// One entry beyond the recorded members is enough to refuse the container.
	entries, err := dir.ReadDir(len(j.Repositories) + 1)
	if err != nil && err != io.EOF {
		return taskworkspace.Failure("inspection_failed", "inspect", j.OperationID, "", root)
	}
	for _, entry := range entries {
		path := filepath.Join(root, entry.Name())
		if !slices.ContainsFunc(j.Repositories, func(repo taskworkspace.Instance) bool {
			return !repo.Removed && managedworkspace.SamePath(repo.Path, path)
		}) {
			return taskworkspace.Failure("worktree_dirty", "inspect", j.OperationID, "", path)
		}
	}
	if len(entries) > len(j.Repositories) {
		return taskworkspace.Failure("worktree_dirty", "inspect", j.OperationID, "", root)
	}
	return nil
}

func (e *Executor) adopt(ctx context.Context, req taskworkspace.Request) error {
	j := &e.journal
	if j.Cleanup != nil {
		return errors.New("cleanup must settle first")
	}
	// A plan frozen before the node spelled paths the way the file system stores
	// them names the same root with different letter case. The receipt moves to
	// the new spelling only once nothing below can refuse the adoption.
	respell := j.Plan.RootPath != req.Plan.RootPath && len(j.Identities) > 0
	if respell && (!e.owned(j.Plan.RootPath) || !managedworkspace.SamePath(j.Plan.RootPath, req.Plan.RootPath)) {
		return errors.New("root requires explicit cleanup")
	}
	reused := []taskworkspace.Instance{}
	for k := range j.Repositories {
		old := &j.Repositories[k]
		if old.State == "materializing" {
			if e.checkRegistration(ctx, old) == "" {
				old.State = "ready"
				if id, err := FileID(old.Path); err == nil {
					j.Identities[old.Path] = id
				} else {
					return err
				}
			} else if entries, err := os.ReadDir(old.Path); err == nil && len(entries) > 0 {
				return errors.New("unfinished instance requires cleanup")
			}
		}
		if old.State != "ready" {
			continue
		}
		found := false
		for i, p := range req.Plan.Repositories {
			source := req.Plan.Source.Repositories.Repositories[i]
			if old.RepoID == p.RepoID && managedworkspace.SamePath(old.Path, p.AbsolutePath) && old.TaskBranch == p.TaskBranch && taskworkspace.Hash(old.Input) == taskworkspace.Hash(source) {
				reused = append(reused, *old)
				found = true
				break
			}
		}
		// A checkout nobody has touched (a failed preparation, or a plan corrected
		// before any work) is this to-do's own leftover: replace it rather than
		// asking for a manual cleanup. Work in it always keeps it.
		if !found && e.withStoreLock(ctx, old, func() string {
			if len(j.Uses) > 0 || e.n.agentRunsIn(old.Path) || !e.discardUnusedWorktree(ctx, old) {
				return "cleanup_retained"
			}
			return ""
		}) != "" {
			return errors.New("successful instance requires explicit cleanup")
		}
	}
	for i := range reused {
		r := &reused[i]
		if r.WorkspaceOrigin() != repository.WorkspaceOriginSharedStore {
			continue
		}
		if code := e.withStoreLock(ctx, r, func() string {
			if !e.sameGitDir(r) {
				return "identity_mismatch"
			}
			return managedworkspace.PinOperationBase(ctx, r.CommonDir, req.OperationID, r.ResolvedCommit, e.git)
		}); code != "" {
			return errors.New(code)
		}
	}
	if respell {
		oldRoot := j.Plan.RootPath
		j.Repositories = reused
		e.respell(oldRoot, req.Plan.RootPath)
		reused = j.Repositories
	}
	j.Tombstones = append(j.Tombstones, j.OperationID)
	j.OperationID = req.OperationID
	j.NodeOperationID = req.OperationID
	j.PreviousOperationID = req.PreviousOperationID
	j.Plan = req.Plan
	j.InputDigest = taskworkspace.InputKey(req.Plan)
	j.State = "preparing"
	j.Repositories = reused
	if len(reused) == 0 {
		j.LocalGitIdentity = ""
	}
	j.Cleanup = nil
	j.ReclaimAttempt, j.ReclaimError = 0, nil
	j.Error = nil
	return e.save()
}

// respell moves the receipt's paths under oldRoot to newRoot, a spelling of the
// same directory that differs only in letter case.
func (e *Executor) respell(oldRoot, newRoot string) {
	move := func(path string) string {
		if path == oldRoot {
			return newRoot
		}
		if rest, ok := strings.CutPrefix(path, oldRoot+string(filepath.Separator)); ok {
			return filepath.Join(newRoot, rest)
		}
		return path
	}
	identities := make(map[string]string, len(e.journal.Identities))
	for path, id := range e.journal.Identities {
		identities[move(path)] = id
	}
	e.journal.Identities = identities
	for i := range e.journal.Repositories {
		e.journal.Repositories[i].Path = move(e.journal.Repositories[i].Path)
	}
}

func (e *Executor) privateCommonDir(repoID string) string {
	return filepath.Join(filepath.Dir(e.path), "git", taskworkspace.Hash(repoID)+".git")
}

func (e *Executor) prepare(ctx context.Context) taskworkspace.Record {
	j := &e.journal
	j.State = "preparing"
	j.LastGitStderrSummary = ""
	for i := range j.Repositories {
		e.reapPrivateGitTemps(&j.Repositories[i])
	}
	if !e.owned(j.Plan.RootPath) {
		if len(j.Plan.Repositories) == 0 && j.Identities[j.Plan.RootPath] != "" {
			return e.fail("identity_mismatch", "reserve", "", j.Plan.RootPath)
		}
		if err := e.claimDir(j.Plan.RootPath); err != nil {
			return e.fail("path_conflict", "reserve", "", j.Plan.RootPath)
		}
	}
	for index, p := range j.Plan.Repositories {
		i := slices.IndexFunc(j.Repositories, func(r taskworkspace.Instance) bool { return r.RepoID == p.RepoID })
		if i < 0 {
			input := j.Plan.Source.Repositories.Repositories[index]
			origin := repository.WorkspaceOriginSharedStore
			var common string
			if input.Local != nil {
				origin, common = repository.WorkspaceOriginManaged, input.Local.CommonDir
			} else {
				common = e.sharedCommonDir(p.RepoID)
				if common == "" {
					return e.fail("source_invalid", "reserve", p.RepoID, p.AbsolutePath)
				}
			}
			j.Repositories = append(j.Repositories, taskworkspace.Instance{RepoID: p.RepoID, Input: input, Origin: origin, RelativePath: p.RelativePath, Path: p.AbsolutePath, CommonDir: common, TaskBranch: p.TaskBranch, State: "pending"})
			i = len(j.Repositories) - 1
			if err := e.save(); err != nil {
				return e.fail("persistence_failed", "reserve", p.RepoID, p.AbsolutePath)
			}
		}
		r := &j.Repositories[i]
		r.Error = nil
		if r.Removed {
			return e.fail("resource_conflict", "prepare", r.RepoID, r.Path)
		}
		if r.State == "ready" {
			if code := e.inspect(ctx, r); code != "" {
				return e.fail(code, "inspect", r.RepoID, r.Path)
			}
			continue
		}
		if stage, code := e.prepareRepository(ctx, r); code != "" {
			rec := e.fail(code, stage, r.RepoID, r.Path)
			if code == "local_objects_missing" {
				rec.Error.Reason = e.localObjectsMissingReason(ctx, r)
			}
			return rec
		}
	}
	j.State = "ready"
	return j.Record
}

func (e *Executor) conflict(req taskworkspace.Request, code, stage string) taskworkspace.Record {
	return taskworkspace.Record{SchemaVersion: 1, WorkspaceID: req.WorkspaceID, OperationID: req.OperationID, NodeOperationID: e.journal.OperationID, PreviousOperationID: req.PreviousOperationID, Plan: req.Plan, InputDigest: taskworkspace.InputKey(req.Plan), State: "failed", Repositories: e.journal.Repositories, Uses: []string{}, Error: taskworkspace.Failure(code, stage, req.OperationID, "", e.journal.Plan.RootPath)}
}
