package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// The write, blob, review and identity shells preserve the node methods' signatures; the bodies run in gitops.

func (n *Node) gitBlob(ctx context.Context, p proto.GitBlobRequest) (*proto.GitBlob, error) {
	return gitopsService(n).GitBlob(ctx, p)
}

func (n *Node) gitReview(ctx context.Context, p proto.GitReviewRequest) (*proto.GitReview, error) {
	return gitopsService(n).GitReview(ctx, p)
}

func (n *Node) gitIdentity(ctx context.Context, cwd string) (proto.RepositoryIdentity, error) {
	return gitopsService(n).GitIdentity(ctx, cwd)
}

func (n *Node) gitStageHunk(ctx context.Context, cwd string, paths []string, patch string, unstage, discard bool) (*gitResult, error) {
	r, err := gitopsService(n).GitStageHunk(ctx, cwd, paths, patch, unstage, discard)
	if err != nil {
		return nil, err
	}
	return makeGitResult(r.Status, r.Commit, r.Output, r.Stash), nil
}

func (n *Node) gitStage(ctx context.Context, cwd string, paths []string, unstage bool) (*gitResult, error) {
	r, err := gitopsService(n).GitStage(ctx, cwd, paths, unstage)
	if err != nil {
		return nil, err
	}
	return makeGitResult(r.Status, r.Commit, r.Output, r.Stash), nil
}

func (n *Node) gitCommit(ctx context.Context, cwd, message string) (*gitResult, error) {
	r, err := gitopsService(n).GitCommit(ctx, cwd, message)
	if err != nil {
		return nil, err
	}
	return makeGitResult(r.Status, r.Commit, r.Output, r.Stash), nil
}

func (n *Node) gitPush(ctx context.Context, cwd string, setUpstream bool) (*gitResult, error) {
	r, err := gitopsService(n).GitPush(ctx, cwd, setUpstream)
	if err != nil {
		return nil, err
	}
	return makeGitResult(r.Status, r.Commit, r.Output, r.Stash), nil
}

func (n *Node) gitSwitch(ctx context.Context, cwd, branch string, create bool, from string) (*gitResult, error) {
	r, err := gitopsService(n).GitSwitch(ctx, cwd, branch, create, from)
	if err != nil {
		return nil, err
	}
	return makeGitResult(r.Status, r.Commit, r.Output, r.Stash), nil
}

func (n *Node) gitStash(ctx context.Context, cwd, op string, index int, message string, untracked bool, oid string) (*gitResult, error) {
	r, err := gitopsService(n).GitStash(ctx, cwd, op, index, message, untracked, oid)
	if err != nil {
		return nil, err
	}
	return makeGitResult(r.Status, r.Commit, r.Output, r.Stash), nil
}

func (n *Node) gitBranches(ctx context.Context, cwd string) (map[string]any, error) {
	branches, defaultBranch, err := gitopsService(n).GitBranches(ctx, cwd)
	if err != nil {
		return nil, err
	}
	res := map[string]any{"branches": branches}
	if defaultBranch != "" {
		res["default"] = defaultBranch
	}
	return res, nil
}
