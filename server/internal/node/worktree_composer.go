package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

func worktreeComposerContext(ctx context.Context, raw json.RawMessage) context.Context {
	var in struct {
		Locale string `json:"locale"`
	}
	_ = json.Unmarshal(raw, &in)
	return i18n.With(ctx, i18n.Resolve(in.Locale))
}

func composerError(ctx context.Context, key string, args ...i18n.Args) error {
	return localws.ComposerError(ctx, key, args...)
}

func rejectComposerFields(ctx context.Context, raw json.RawMessage) error {
	var in map[string]json.RawMessage
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	keys := make(map[string]struct{}, len(in))
	for key := range in {
		keys[key] = struct{}{}
	}
	if key, ok := workspace.HasComposerLegacyField(keys); ok {
		_ = key
		return composerError(worktreeComposerContext(ctx, raw), "composer_required")
	}
	return nil
}

func (orcaLocal) ComposerRepo(ctx context.Context, path string) (proto.WorktreePrepare, error) {
	repo, err := localws.RepoAt(ctx, path)
	if err != nil {
		return proto.WorktreePrepare{}, err
	}
	if err = localws.RequireCommit(ctx, repo); err != nil {
		return proto.WorktreePrepare{}, err
	}
	return proto.WorktreePrepare{Root: repo.Root(), RepoName: repo.Name(), Branch: repo.Branch()}, nil
}

func (orcaLocal) CheckBranch(ctx context.Context, dir, branch string) error {
	return localws.CheckBranch(ctx, dir, branch)
}
func (orcaLocal) BranchExists(ctx context.Context, dir, branch string) bool {
	return localws.BranchExists(ctx, dir, branch)
}

// Composer operations use runtime identities, never a client-supplied checkout path. Legacy branch/path creation
// remains available to old clients and other terminal hosts.
func (n *Node) orcaWorkspace(ctx context.Context, kind, id string) (*orcahost.Host, orcahost.Worktree, []orcahost.Worktree, func(), error) {
	if kind != "orca" || id == "" {
		return nil, orcahost.Worktree{}, nil, nil, composerError(ctx, "workspace_required")
	}
	h, err := n.hostOfKind(kind)
	if err != nil {
		return nil, orcahost.Worktree{}, nil, nil, err
	}
	o, ok := h.(*orcaHost)
	if !ok {
		return nil, orcahost.Worktree{}, nil, nil, composerError(ctx, "unavailable")
	}
	w, trees, err := o.ComposerWorkspace(ctx, id)
	return o.Host, w, trees, func() { _ = n.refreshHosts(ctx, o) }, err
}

func (n *Node) worktreeComposerPrepare(ctx context.Context, kind, id string) (proto.WorktreePrepare, error) {
	return orcahost.Composer(n.orcaWorkspace).Prepare(ctx, kind, id)
}

func (n *Node) worktreeCompose(ctx context.Context, kind, id string, raw json.RawMessage) (proto.WorktreeCreateResult, error) {
	return orcahost.Composer(n.orcaWorkspace).Create(ctx, kind, id, raw, localws.MaxBranch)
}

func (n *Node) worktreeSources(ctx context.Context, kind, id string, raw json.RawMessage) (any, error) {
	return orcahost.Composer(n.orcaWorkspace).Sources(ctx, kind, id, raw)
}

func (n *Node) worktreeSavePreset(ctx context.Context, kind, id string, raw json.RawMessage) (any, error) {
	return orcahost.Composer(n.orcaWorkspace).SavePreset(ctx, kind, id, raw)
}
