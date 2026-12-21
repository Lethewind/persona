package gitops

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// Deps is the narrow set of node capabilities the Git orchestration needs. The node root implements it against the
// live Node: home resolution, the path guard, the trusted repository-adapter registry, the GitHub CLI lookup and the
// delivery-aware refusal. Git command orchestration itself lives here.
type Deps interface {
	Home() string
	// GuardRepoPath enforces the node's file-read limits on a path inside a repository root.
	GuardRepoPath(root, path string) error
	Adapters() PRAdapterPort
	LookGH() (string, error)
	GHMissing(err error) string
	// Refuse builds the coded rpc.Error the Git panel's older panes.git path returns, including its delivery marker.
	Refuse(code, message string) error
	// CheckpointRefs lists the session's checkpoint refs for review base resolution.
	CheckpointRefs(ctx context.Context, root, session string) ([]CheckpointRef, error)
}

// PRAdapterPort is the repository-adapter surface the PR orchestration reads: the registered trusted adapters and a
// generic JSON call. The node keeps the command execution and the trusted configuration.
type PRAdapterPort interface {
	Available() bool
	Infos() []repositorywire.AdapterInfo
	Call(ctx context.Context, req repositorywire.AdapterCallRequest) repositorywire.AdapterCallResponse
}

// Service is the Git command orchestration core. It is safe for concurrent use; its only mutable package state is the
// per-repository write locks and the bounded place caches.
type Service struct {
	d Deps
}

// New builds a Service backed by d.
func New(d Deps) *Service { return &Service{d: d} }

// CheckpointRef is one review-relevant checkpoint ref. Its fields stay unexported so the package adds no
// app-exported-record; the node adapter constructs it through NewCheckpointRef.
type CheckpointRef struct {
	ref  string
	hash string
	turn int64
}

// NewCheckpointRef builds a CheckpointRef for the node adapter.
func NewCheckpointRef(ref, hash string, turn int64) CheckpointRef {
	return CheckpointRef{ref: ref, hash: hash, turn: turn}
}

// realPath resolves a path through symlinks best effort, matching the node's package-level helper.
func realPath(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

// firstLine keeps the first line of a Git/gh message, cut to a whole character.
func firstLine(s string) string { return nodekit.FirstLine(s) }

// splitNul splits a NUL-terminated Git output into its records.
func splitNul(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\x00"), "\x00")
}

// gitWithEnvInput runs git with extra environment and stdin, returning stdout and a git-classified error. It is used
// to hash a review blob from stdin without a temporary file.
func gitWithEnvInput(ctx context.Context, dir string, env []string, in io.Reader, args ...string) (string, error) {
	cmd := gitCmd(ctx, dir, args...)
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdin = in
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), gitFailed(ctx, args, errb.String(), err)
	}
	return out.String(), nil
}

// conflictData is the rpc.Error Data for a conflict refusal: the files the operation would overwrite.
type conflictData struct {
	Files []string `json:"files"`
}

// The panes.git / git.pull refusal codes (#1888). They are the wire strings the hub's clients localize; the node
// root aliases its older constants to these so one literal source remains.
const (
	OpNoDirectory    = "no_directory"
	OpNotRepo        = "not_a_repository"
	OpDetached       = "detached_head"
	OpNoUpstream     = "no_upstream"
	OpUncommitted    = "uncommitted_changes"
	OpNotFastForward = "not_fast_forward"
	OpPushRejected   = "push_rejected"
	OpPullFailed     = "pull_failed"
	OpPushFailed     = "push_failed"
	OpFetchFailed    = "fetch_failed"
)
