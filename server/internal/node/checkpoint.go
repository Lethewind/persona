package node

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/checkpointrewind"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
)

// checkpointPort is what a session's turn checkpoints need of the node (#12533): Git, and where a session's folder and
// its fork worktrees are. The captures, their state and their rules are checkpointrewind's.
type checkpointPort struct {
	localws.EnvGit
	n *Node
}

func (p checkpointPort) GitDir(cwd string) (string, error) { return gitopsService(p.n).GitDir(cwd) }
func (p checkpointPort) SessionCwd(session string) string {
	if p.n.state != nil {
		if st, ok := p.n.state.Get(session); ok {
			return st.Cwd()
		}
	}
	return ""
}
func (p checkpointPort) WorktreeBase(root string) string {
	h, _ := p.n.hostOfKind("")
	return filepath.Join(p.n.localWorkspace().CheckoutsDir(h, filepath.Base(filepath.Clean(root))), "forks")
}

func init() {
	nodeRPC("checkpoint.list", (*Node).checkpointListRPC)
	nodeRPC("checkpoint.preview", (*Node).checkpointPreviewRPC)
	nodeRPC("checkpoint.restore", (*Node).checkpointRestoreRPC)
	nodeRPC("checkpoint.fork", (*Node).checkpointForkRPC)
	nodeRPC("checkpoint.discard", (*Node).checkpointDiscardRPC)
}

func (n *Node) checkpointSessionGuard(ctx context.Context, session, action string) error {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return err
	}
	if n.sessionFlags().Visitor(session) {
		return refusal("visitor_unsupported", "Visitor sessions cannot "+action+" checkpoints.", nil)
	}
	return nil
}

func (n *Node) checkpointListRPC(ctx context.Context, p struct {
	SessionID string `json:"session_id"`
	Cwd       string `json:"cwd"`
}) (map[string]any, error) {
	if p.SessionID == "" {
		return nil, errors.New("checkpoint.list needs session_id")
	}
	points, err := checkpointrewind.List(ctx, checkpointPort{n: n}, p.SessionID, p.Cwd)
	if err != nil {
		return nil, err
	}
	res := map[string]any{"checkpoints": points}
	if skip, ok := n.checkpoints.LastSkip(p.SessionID); ok {
		res["last_skip"] = skip
	}
	return res, nil
}

func (n *Node) checkpointPreviewRPC(ctx context.Context, p assistantwire.CheckpointPreviewRequest) (assistantwire.CheckpointPreviewResponse, error) {
	if strings.TrimSpace(string(p.SessionID)) == "" || p.Turn <= 0 {
		return assistantwire.CheckpointPreviewResponse{}, errors.New("checkpoint.preview needs session_id and a positive turn")
	}
	if err := n.checkpointSessionGuard(ctx, string(p.SessionID), "preview"); err != nil {
		return assistantwire.CheckpointPreviewResponse{}, err
	}
	return checkpointrewind.PreviewTurn(ctx, checkpointPort{n: n}, string(p.SessionID), p.Turn, p.Cwd)
}

func (n *Node) checkpointRestoreRPC(ctx context.Context, p struct {
	SessionID string `json:"session_id"`
	Cwd       string `json:"cwd"`
	Turn      int64  `json:"turn"`
}) (map[string]any, error) {
	if p.SessionID == "" || p.Turn <= 0 {
		return nil, errors.New("checkpoint.restore needs session_id and a positive turn")
	}
	if err := n.checkpointSessionGuard(ctx, p.SessionID, "restore"); err != nil {
		return nil, err
	}
	return checkpointrewind.RestoreTurn(ctx, checkpointPort{n: n}, n.logf, p.SessionID, p.Turn, p.Cwd)
}

func (n *Node) checkpointForkRPC(ctx context.Context, p assistantwire.CheckpointForkNodeRequest) (assistantwire.CheckpointForkNodeResult, error) {
	if p.SessionID == "" || p.Turn <= 0 {
		return assistantwire.CheckpointForkNodeResult{}, errors.New("checkpoint.fork needs session_id and a positive turn")
	}
	if err := n.checkpointSessionGuard(ctx, string(p.SessionID), "fork"); err != nil {
		return assistantwire.CheckpointForkNodeResult{}, err
	}
	return checkpointrewind.ForkToWorktree(ctx, checkpointPort{n: n}, string(p.SessionID), p.Turn, p.Cwd, p.Branch)
}

func (n *Node) checkpointDiscardRPC(ctx context.Context, p assistantwire.CheckpointDiscardNodeRequest) (assistantwire.CheckpointDiscardNodeResult, error) {
	if strings.TrimSpace(p.Path) == "" {
		return assistantwire.CheckpointDiscardNodeResult{}, errors.New("checkpoint.discard needs path")
	}
	path := proto.ExpandHome(strings.TrimSpace(p.Path), n.home)
	if filepath.IsAbs(path) {
		if err := n.localWorkspace().GuardBackendDeletion(path); err != nil {
			return assistantwire.CheckpointDiscardNodeResult{}, err
		}
	}
	return checkpointrewind.DiscardWorktree(ctx, checkpointPort{n: n}, path, p.Branch, p.Root)
}
