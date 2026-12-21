// Package taskworkspace defines the opt-in backend preparation contract. Legacy
// execution workspaces and engine workspace IDs retain their existing meanings.
package taskworkspace

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

const Capability = nodeproto.TaskWorkspace
const MethodPrefix = "task.workspace."
const MirrorSyncRequired = "mirror_sync_required"

// The preparation budgets are the node contract's (nodeproto), which the hub links too.
const (
	GitTimeout       = nodeproto.TaskWorkspaceGitSeconds * time.Second
	ColdFetchTimeout = nodeproto.TaskWorkspaceColdFetchSeconds * time.Second
	RPCTimeout       = nodeproto.TaskWorkspaceRPCSeconds * time.Second
)

// PrepareTimeout budgets ref discovery and a cold fetch for each sequential
// remote source, with time for local setup and the reply.
func PrepareTimeout(remoteRepos int) time.Duration {
	return time.Duration(nodeproto.TaskWorkspacePrepareSeconds(remoteRepos)) * time.Second
}

// Capabilities is the response to the read-only task.workspace.capabilities probe.
type Capabilities = nodeproto.TaskWorkspaceCapabilities

// LocalSourceMethod inspects a source directory without consulting a terminal host.
const LocalSourceMethod = "workspace.naming.local-source"

type LocalSourceRequest = repository.LocalSourceRequest
type LocalSource = repository.LocalSource

type Problem struct {
	Code        string   `json:"code"`
	Stage       string   `json:"stage"`
	RepoID      string   `json:"repo_id,omitempty"`
	Path        string   `json:"path,omitempty"`
	OperationID string   `json:"operation_id"`
	Actions     []string `json:"actions"`
	// Reason carries the underlying cause for an indeterminate code such as operation_unknown (timeout, closed
	// connection, node rejection…), which Error() and the bare code alone lose (#21297). Diagnostics only; omitempty
	// keeps every existing wire record byte-identical when there is no reason.
	Reason string `json:"reason,omitempty"`
}

func (p *Problem) Error() string {
	if p == nil {
		return "task_workspace_unknown"
	}
	if p.Reason != "" {
		return "task_workspace_" + p.Code + ": " + p.Reason
	}
	return "task_workspace_" + p.Code
}

// ProblemCode exposes the stable diagnostic code to neutral error classifiers, which then need not import this
// package and so stay leaves.
func (p *Problem) ProblemCode() string {
	if p == nil {
		return ""
	}
	return p.Code
}

// WithReason records the underlying cause on a failure and returns it for chaining. A nil cause leaves it unset.
func (p *Problem) WithReason(err error) *Problem {
	if p != nil && err != nil {
		p.Reason = err.Error()
	}
	return p
}

// FailureReason is Failure with the underlying cause attached, for codes (operation_unknown…) whose meaning is
// otherwise indeterminate.
func FailureReason(code, stage, operation, repo, path string, cause error) *Problem {
	return Failure(code, stage, operation, repo, path).WithReason(cause)
}

func Failure(code, stage, operation, repo, path string) *Problem {
	actions := []string{"inspect", "retry", "cancel"}
	if code == "operation_unknown" || code == "operation_busy" {
		actions = []string{"inspect"}
	}
	if code == "operation_conflict" || code == "resource_conflict" {
		actions = []string{"inspect", "cancel", "cleanup", "prepare_new"}
	}
	if code == "ref_not_found" || code == "ref_invalid" || code == "invalid_path" || code == "path_symlink" || code == "base_scope_denied" || code == "path_conflict" || code == "naming_incomplete" {
		actions = []string{"inspect", "cancel", "edit_inputs", "prepare_new"}
	}
	if stage == "start" && (code == "unsupported" || code == "engine_start_failed") {
		actions = []string{"inspect", "retry_start", "switch_engine"}
	}
	if stage == "start" && code == "result_mismatch" {
		actions = []string{"inspect", "stop_session"}
	}
	return &Problem{Code: code, Stage: stage, RepoID: repo, Path: path, OperationID: operation, Actions: actions}
}

type Instance struct {
	RepoID         string                           `json:"repo_id"`
	Input          repository.PreparationRepository `json:"input"`
	Origin         repository.WorkspaceOrigin       `json:"origin,omitempty"`
	RelativePath   string                           `json:"relative_path"`
	Path           string                           `json:"path"`
	CommonDir      string                           `json:"common_dir"`
	TaskBranch     string                           `json:"task_branch"`
	ResolvedRef    string                           `json:"resolved_ref,omitempty"`
	ResolvedCommit string                           `json:"resolved_commit,omitempty"`
	State          string                           `json:"state"`
	CurrentHead    string                           `json:"current_head,omitempty"`
	// CurrentBranch is the branch the checkout had when it was last inspected:
	// the task branch, or a feature branch an Agent switched to inside it.
	CurrentBranch string                       `json:"current_branch,omitempty"`
	Dirty         bool                         `json:"dirty"`
	Removed       bool                         `json:"removed"`
	BranchDeleted bool                         `json:"branch_deleted"`
	Error         *Problem                     `json:"error,omitempty"`
	SeedKind      repository.WorkspaceSeedKind `json:"seed_kind,omitempty"`
	SeedSource    string                       `json:"seed_source,omitempty"` // Actual Git transport or local common directory.
}

// WorkspaceOrigin reads explicit provenance or derives it from a pre-origin
// managed receipt. A local source shares its user's CommonDir with the new
// worktree. Remote receipts used one private Git store per workspace and repo.
// Borrowed checkouts have no managed operation. A newer origin value is kept
// in the record and reported as unknown to callers of this method.
func (r Instance) WorkspaceOrigin() repository.WorkspaceOrigin {
	switch r.Origin {
	case "":
		if r.Input.Local != nil {
			return repository.WorkspaceOriginManaged
		}
		return repository.WorkspaceOriginLegacyPrivate
	case repository.WorkspaceOriginManaged, repository.WorkspaceOriginBorrowedLocal,
		repository.WorkspaceOriginLegacyPrivate, repository.WorkspaceOriginSharedStore:
		return r.Origin
	default:
		return repository.WorkspaceOriginUnknown
	}
}

type CleanupResult struct {
	Removed       bool     `json:"removed"`
	RetainedPaths []string `json:"retained_paths"`
	// ReleasedBytes is measured only for paths actually removed. Nil means unavailable.
	ReleasedBytes *int64 `json:"released_bytes,omitempty"`
}

// Launch is the Node receipt for the one session using a backend workspace.
type Launch struct {
	ExpectedSessionID string `json:"expected_session_id,omitempty"`
	UseID             string `json:"use_id"`
	SessionID         string `json:"session_id,omitempty"`
	TaskDispatch      bool   `json:"task_dispatch,omitempty"`
}
type Record struct {
	// IdleChecked acknowledges the strict inspection request on this reply only.
	IdleChecked         bool                         `json:"idle_checked,omitempty"`
	Launch              *Launch                      `json:"launch,omitempty"`
	SchemaVersion       int                          `json:"schema_version"`
	WorkspaceID         string                       `json:"workspace_id"`
	OperationID         string                       `json:"operation_id"`
	NodeOperationID     string                       `json:"node_operation_id,omitempty"`
	PreviousOperationID string                       `json:"previous_operation_id,omitempty"`
	Plan                workspacenaming.Plan         `json:"plan"`
	InputDigest         string                       `json:"input_digest"`
	State               string                       `json:"state"`
	Repositories        []Instance                   `json:"repositories"`
	Revision            int64                        `json:"revision"`
	Error               *Problem                     `json:"error,omitempty"`
	Cleanup             *CleanupResult               `json:"cleanup,omitempty"`
	Uses                []string                     `json:"uses"`
	ReclaimClaim        *ReclaimClaim                `json:"reclaim_claim,omitempty"`   // Manager only
	ReclaimAttempt      int64                        `json:"reclaim_attempt,omitempty"` // Node acknowledgement
	ReconciledAttempt   int64                        `json:"reconciled_attempt,omitempty"`
	LastSelection       *selectionReceipt            `json:"last_selection,omitempty"`   // Manager only
	ReclaimFailures     *reclaimFailures             `json:"reclaim_failures,omitempty"` // Manager only
	ReclaimError        *Problem                     `json:"reclaim_error,omitempty"`
	StoragePreview      []repository.StorageResource `json:"storage_preview,omitempty"`  // Node reply only
	StorageRemovals     []repository.StorageRemoval  `json:"storage_removals,omitempty"` // Node reply only
	DeliveryMerges      []MergeProof                 `json:"delivery_merges,omitempty"`  // Manager only
	MergeProbes         []string                     `json:"merge_probes,omitempty"`     // Manager only
	// MirrorSyncResults are observations for this prepare RPC. They do not
	// become part of the Node receipt or the Manager's workspace ledger.
	MirrorSyncResults []repository.MirrorInfo `json:"mirror_sync_results,omitempty"`
}
type Request struct {
	// CheckIdle requests a fresh ownership check on inspect. Older nodes omit IdleChecked.
	CheckIdle           bool                 `json:"check_idle,omitempty"`
	WorkspaceID         string               `json:"workspace_id"`
	OperationID         string               `json:"operation_id"`
	PreviousOperationID string               `json:"previous_operation_id,omitempty"`
	Plan                workspacenaming.Plan `json:"plan"`
	Force               bool                 `json:"force,omitempty"`
	DeleteBranch        bool                 `json:"delete_branch,omitempty"`
	UseID               string               `json:"use_id,omitempty"`
	// TaskDispatch preserves ordinary task launcher and terminal placement.
	// It is sent only on start and is excluded from preparation identity.
	TaskDispatch bool `json:"task_dispatch,omitempty"`
	// MirrorRepos names repo IDs in Plan that have an opt-in managed bare mirror enabled on this Node.
	// Transient per-call hint only; excluded from InputKey and backward-compatible with older Nodes.
	MirrorRepos      []string `json:"mirror_repos,omitempty"`
	MirrorTTLSeconds int      `json:"mirror_ttl_seconds,omitempty"`
	// InlineMirrorRefresh reserves time to refresh MirrorRepos before fetching
	// workspace sources. Send it only to Nodes advertising MirrorCacheOnly.
	InlineMirrorRefresh bool `json:"inline_mirror_refresh,omitempty"`
	// Cache-only repositories must resolve and seed from their local mirror,
	// without a fetch or direct fallback to the upstream repository.
	MirrorCacheOnlyRepos []string        `json:"mirror_cache_only_repos,omitempty"`
	Reclaim              *ReclaimRequest `json:"reclaim,omitempty"`
}

// PrepareTimeout preserves the workspace budget for pre-ensured mirror hints.
// A negotiated inline refresh reserves extra time for each eligible remote.
func (r Request) PrepareTimeout() time.Duration {
	remote := 0
	for _, source := range r.Plan.Source.Repositories.Repositories {
		if source.Local == nil {
			remote++
		}
	}
	timeout := PrepareTimeout(remote)
	if r.InlineMirrorRefresh {
		timeout += time.Duration(min(remote, len(r.MirrorRepos))) * repository.MirrorEnsureTimeout
	}
	return timeout
}

func (r Record) Request() Request {
	return Request{WorkspaceID: r.WorkspaceID, OperationID: r.OperationID, PreviousOperationID: r.PreviousOperationID, Plan: r.Plan}
}

// InferLegacyOrigins fills the optional origin on records from older Nodes and
// database rows. Origin is observational metadata outside the frozen plan.
func (r *Record) InferLegacyOrigins() {
	for i := range r.Repositories {
		instance := &r.Repositories[i]
		if instance.Origin == "" {
			instance.Origin = instance.WorkspaceOrigin()
		}
	}
}

func Hash(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// InputKey excludes presentation and the planning clock; physical and source
// choices remain part of the identity. A retry always keeps the original Plan.
func InputKey(p workspacenaming.Plan) string {
	return Hash(struct {
		Manager, Todo, Machine, Root string
		Layout                       repository.Layout
		Repositories                 []workspacenaming.RepositoryPlan
		Sources                      []repository.PreparationRepository
	}{p.Source.Manager, p.Source.TodoID, p.Source.MachineID, p.RootPath, p.Source.Layout, p.Repositories, p.Source.Repositories.Repositories})
}
func ValidRequest(r Request) bool {
	if !workspacenaming.ValidOperationID(r.WorkspaceID) || !workspacenaming.ValidOperationID(r.OperationID) {
		return false
	}
	if r.PreviousOperationID != "" && !workspacenaming.ValidOperationID(r.PreviousOperationID) {
		return false
	}
	return workspacenaming.CheckPlan(r.Plan) == nil && r.Plan.Source.Manager != "" && r.Plan.Source.MachineID != "" &&
		len(r.Plan.Repositories) <= repository.MaxTaskRepositories
}

// GitEnv keeps the Node's credential helpers and SSH configuration, but removes
// repository locators which could redirect a command into an unrelated checkout.
func GitEnv(env []string) []string {
	out := make([]string, 0, len(env)+8)
	for _, item := range env {
		key, _, _ := strings.Cut(item, "=")
		if strings.HasPrefix(key, "GIT_CONFIG") || strings.HasPrefix(key, "GIT_TRACE") {
			continue
		}
		switch key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_SHALLOW_FILE", "GIT_CEILING_DIRECTORIES", "GIT_OPTIONAL_LOCKS", "GIT_TERMINAL_PROMPT", "GIT_ASKPASS", "LC_ALL", "SSH_ASKPASS", "GCM_INTERACTIVE":
			continue
		}
		out = append(out, item)
	}
	return append(out, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "SSH_ASKPASS=", "GCM_INTERACTIVE=never", "LC_ALL=C")
}

// ValidateReady rejects incomplete or mismatched successful results at the
// Manager persistence boundary. Node inspection owns physical Git attestation.
func ValidateReady(r Record) error {
	if r.State != "ready" {
		return nil
	}
	return validateInstances(r, false)
}

// ValidateCleanup checks the instances of an inspected cleanup candidate against
// its plan. A partial cleanup receipt can account for an already removed path.
// Any instance still present must satisfy the same checks as a ready checkout.
func ValidateCleanup(r Record) error {
	if r.Cleanup != nil && r.Cleanup.Removed {
		for _, repo := range r.Repositories {
			if !repo.Removed {
				return Failure("result_mismatch", "cleanup", r.OperationID, repo.RepoID, repo.Path)
			}
		}
	}
	return validateInstances(r, r.Cleanup != nil)
}

func validateInstances(r Record, allowRemoved bool) error {
	sources := r.Plan.Source.Repositories.Repositories
	if len(r.Repositories) != len(r.Plan.Repositories) || len(r.Repositories) != len(sources) {
		return Failure("result_mismatch", "manager", r.OperationID, "", r.Plan.RootPath)
	}
	planByID := make(map[string]workspacenaming.RepositoryPlan, len(r.Plan.Repositories))
	for _, p := range r.Plan.Repositories {
		if p.RepoID == "" {
			return Failure("result_mismatch", "manager", r.OperationID, "", r.Plan.RootPath)
		}
		if _, dup := planByID[p.RepoID]; dup {
			return Failure("result_mismatch", "manager", r.OperationID, p.RepoID, p.AbsolutePath)
		}
		planByID[p.RepoID] = p
	}
	sourceByID := make(map[string]repository.PreparationRepository, len(sources))
	for _, s := range sources {
		if s.RepoID == "" {
			return Failure("result_mismatch", "manager", r.OperationID, "", r.Plan.RootPath)
		}
		if _, dup := sourceByID[s.RepoID]; dup {
			return Failure("result_mismatch", "manager", r.OperationID, s.RepoID, r.Plan.RootPath)
		}
		sourceByID[s.RepoID] = s
	}
	seen := make(map[string]bool, len(r.Repositories))
	for _, instance := range r.Repositories {
		if instance.RepoID == "" || seen[instance.RepoID] {
			return Failure("result_mismatch", "manager", r.OperationID, instance.RepoID, instance.Path)
		}
		seen[instance.RepoID] = true
		p, hasPlan := planByID[instance.RepoID]
		src, hasSrc := sourceByID[instance.RepoID]
		if !hasPlan || !hasSrc || instance.Path != p.AbsolutePath || instance.RelativePath != p.RelativePath ||
			instance.TaskBranch != p.TaskBranch || Hash(instance.Input) != Hash(src) || instance.Removed && !allowRemoved {
			return Failure("result_mismatch", "manager", r.OperationID, instance.RepoID, instance.Path)
		}
		if instance.Removed {
			continue
		}
		_, err := repository.NormalizeRef(repository.RequestedRef{Kind: "commit", Value: instance.ResolvedCommit})
		matched := err == nil && instance.State == "ready" && instance.CommonDir != ""
		if local := instance.Input.Local; local != nil {
			matched = matched && instance.CommonDir == local.CommonDir && instance.ResolvedCommit == local.Commit
		}
		if !matched {
			return Failure("result_mismatch", "manager", r.OperationID, instance.RepoID, instance.Path)
		}
	}
	return nil
}
