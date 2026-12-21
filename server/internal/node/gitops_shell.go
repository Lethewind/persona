package node

import (
	"context"
	"encoding/json"
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

// The Git orchestration's value records live in node/workspace/gitops. These aliases keep the node root's existing
// white-box callers, wire shapes and tests naming the same types; an alias adds no app-exported-record, and the rename
// baseline carries the moved records from internal/node to workspace/gitops.
type (
	GitCommit     = gitops.GitCommit
	GitFile       = gitops.GitFile
	GitStatus     = gitops.GitStatus
	GitPullResult = gitops.GitPullResult
	GitShow       = gitops.GitShow
	GitPR         = gitops.GitPR
	GitCheck      = gitops.GitCheck
	GitPRThread   = gitops.GitPRThread
	GitPRComment  = gitops.GitPRComment
	GitStashEntry = gitops.GitStashEntry
	GitBranch     = gitops.GitBranch
)

// gitResult is the node boundary's view of a Git write result. The orchestration keeps its own unexported result
// DTO; the shell converts the exported fields into this wire-facing shape.
type gitResult struct {
	Status *GitStatus      `json:"status"`
	Commit *GitCommit      `json:"commit,omitempty"`
	Output string          `json:"output,omitempty"`
	Stash  []GitStashEntry `json:"stashes,omitempty"`
}

// makeGitResult maps the gitops write DTO's exported fields into the node boundary result. The gitops DTO stays
// unexported (it adds no app-exported-record), so call sites infer its type and pass its fields here.
func makeGitResult(status *GitStatus, commit *GitCommit, output string, stash []GitStashEntry) *gitResult {
	return &gitResult{Status: status, Commit: commit, Output: output, Stash: stash}
}

// git primitives the rest of the node root still calls directly (checkpoint rewind, workspace and delivery reads).
// They are the same local workspace Git runners the gitops package uses, so there is one implementation.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	return localws.Git(ctx, dir, args...)
}

func gitCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	return localws.GitCmd(ctx, dir, args...)
}

func gitTimed(ctx context.Context, dir string, timeout time.Duration, args ...string) (string, error) {
	return localws.GitTimed(ctx, dir, timeout, args...)
}

func gitFailed(ctx context.Context, args []string, stderr string, err error) error {
	return localws.GitFailed(ctx, args, stderr, err)
}

func gitSubcommand(args []string) string { return localws.GitSubcommand(args) }

// Pure path/status/origin helpers the node root and its white-box tests still name; the implementations moved with the
// Git body and stay single-source in gitops.
func parseStatusV2(out string, st *GitStatus) []GitFile { return gitops.ParseStatusV2(out, st) }

func pointedGitDir(file, dir string) string { return gitops.PointedGitDir(file, dir) }

func commonDir(gitDir string) string { return gitops.CommonDir(gitDir) }

func canonicalGitOrigin(remote, root string) string { return gitops.CanonicalGitOrigin(remote, root) }

func gitNetworkOrigin(host, repository, user string) string {
	return gitops.GitNetworkOrigin(host, repository, user)
}

// ---- read and panel shells: signatures and wire maps stay exactly as before ----

func (n *Node) gitDir(cwd string) (string, error) { return gitopsService(n).GitDir(cwd) }

func (n *Node) guardRepoPath(root, path string) error {
	return gitopsDeps{n: n}.GuardRepoPath(root, path)
}

func (n *Node) gitStatus(ctx context.Context, cwd string) (*GitStatus, error) {
	return gitopsService(n).GitStatus(ctx, cwd)
}

func (n *Node) gitPull(ctx context.Context, cwd string) (*GitPullResult, error) {
	return gitopsService(n).GitPull(ctx, cwd)
}

func (n *Node) gitDiff(ctx context.Context, cwd, path string, staged bool) (map[string]any, error) {
	out, truncated, err := gitopsService(n).GitDiff(ctx, cwd, path, staged)
	if err != nil {
		return nil, err
	}
	return map[string]any{"path": path, "diff": out, "truncated": truncated}, nil
}

func (n *Node) gitShow(ctx context.Context, cwd, hash string) (*GitShow, error) {
	return gitopsService(n).GitShow(ctx, cwd, hash)
}

func (n *Node) gitLog(ctx context.Context, cwd string, skip, limit int) ([]GitCommit, error) {
	return gitopsService(n).GitLog(ctx, cwd, skip, limit)
}

// prWireMap rebuilds the legacy git.pr map. An absent PR is an untyped nil so the wire and the white-box assertion
// out["pr"] == nil hold; a present PR is the value (not a pointer) the existing tests type-assert.
func prWireMap(pr *GitPR, branch string) map[string]any {
	m := map[string]any{"branch": branch}
	if pr == nil {
		m["pr"] = nil
	} else {
		m["pr"] = *pr
	}
	return m
}

func (n *Node) gitPR(ctx context.Context, cwd string) (map[string]any, error) {
	pr, branch, err := gitopsService(n).GitPR(ctx, cwd)
	if err != nil {
		return nil, err
	}
	return prWireMap(pr, branch), nil
}

func (n *Node) gitPRCreate(ctx context.Context, cwd, title, body, base string, draft bool) (map[string]any, error) {
	pr, branch, err := gitopsService(n).GitPRCreate(ctx, cwd, title, body, base, draft)
	if err != nil {
		return nil, err
	}
	return prWireMap(pr, branch), nil
}

func (n *Node) gitPRMerge(ctx context.Context, cwd string, number int, method string, auto, autoOff bool) (map[string]any, error) {
	pr, branch, err := gitopsService(n).GitPRMerge(ctx, cwd, number, method, auto, autoOff)
	if err != nil {
		return nil, err
	}
	return prWireMap(pr, branch), nil
}

func (n *Node) gitPROwnership(ctx context.Context, cwd string, requested string) (map[string]any, error) {
	o, err := gitopsService(n).GitPROwnership(ctx, cwd, requested)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"branch":   o.Branch,
		"head_oid": o.HeadOID,
		"viewer":   o.Viewer,
		"pr": map[string]string{
			"url": o.PR.URL, "author": o.PR.Author, "head": o.PR.Head, "head_oid": o.PR.OID,
		},
	}, nil
}

func (n *Node) gitPRURLIdentity(ctx context.Context, requested string) (map[string]any, error) {
	o, err := gitopsService(n).GitPRURLIdentity(ctx, requested)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"url_verified": o.URLVerified,
		"viewer":       o.Viewer,
		"pr": map[string]string{
			"url": o.PR.URL, "author": o.PR.Author, "head": o.PR.Head, "head_oid": o.PR.OID,
		},
	}, nil
}

// gitWrite is the Git panel write/PR dispatcher. The parameter shape and method switch stay in the node boundary; the
// operations themselves are gitops.Service methods reached through the shells below.
func (n *Node) gitWrite(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var p struct {
		Cwd         string   `json:"cwd"`
		Paths       []string `json:"paths"`
		Patch       string   `json:"patch"`
		Unstage     bool     `json:"unstage"`
		Discard     bool     `json:"discard"`
		Message     string   `json:"message"`
		SetUpstream bool     `json:"set_upstream"`
		Branch      string   `json:"branch"`
		Create      bool     `json:"create"`
		From        string   `json:"from"`
		Op          string   `json:"op"`
		Index       *int     `json:"index"`
		OID         string   `json:"oid"`
		Untracked   bool     `json:"untracked"`
		Title       string   `json:"title"`
		Body        string   `json:"body"`
		Base        string   `json:"base"`
		Draft       bool     `json:"draft"`
		Number      int      `json:"number"`
		Method      string   `json:"method"`
		Auto        bool     `json:"auto"`
		AutoOff     bool     `json:"auto_off"`
		Ownership   bool     `json:"ownership"`
		URLOnly     bool     `json:"url_only"`
		PRURL       string   `json:"pr_url"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	switch method {
	case methodGitStage:
		if p.Patch != "" || p.Discard {
			return n.gitStageHunk(ctx, p.Cwd, p.Paths, p.Patch, p.Unstage, p.Discard)
		}
		return n.gitStage(ctx, p.Cwd, p.Paths, p.Unstage)
	case methodGitCommit:
		return n.gitCommit(ctx, p.Cwd, p.Message)
	case methodGitPush:
		return n.gitPush(ctx, p.Cwd, p.SetUpstream)
	case methodGitBranches:
		return n.gitBranches(ctx, p.Cwd)
	case methodGitSwitch:
		return n.gitSwitch(ctx, p.Cwd, p.Branch, p.Create, p.From)
	case methodGitStash:
		index := -1
		if p.Index != nil {
			index = *p.Index
		}
		return n.gitStash(ctx, p.Cwd, p.Op, index, p.Message, p.Untracked, p.OID)
	case methodGitPR:
		if p.Ownership {
			if p.URLOnly {
				return n.gitPRURLIdentity(ctx, p.PRURL)
			}
			return n.gitPROwnership(ctx, p.Cwd, p.PRURL)
		}
		return n.gitPR(ctx, p.Cwd)
	case methodGitPRCreate:
		return n.gitPRCreate(ctx, p.Cwd, p.Title, p.Body, p.Base, p.Draft)
	default: // git.pr_merge
		return n.gitPRMerge(ctx, p.Cwd, p.Number, p.Method, p.Auto, p.AutoOff)
	}
}
