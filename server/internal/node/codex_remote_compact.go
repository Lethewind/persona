package node

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/proto"
)

// The pure /compact command predicate lives in codexdaemon (W9-A5a); the
// node keeps the owner lookup, the fresh thread/read busy check and the
// thread/compact/start RPC orchestration.

// codexCompactCommand: text is Codex's /compact and nothing else, with no photos.
func codexCompactCommand(text string, images []proto.Image) bool {
	return codexdaemon.CompactCommand(text, len(images))
}

// compactCodex compacts the thread of session id, which its app-server runs and Persona has joined, while no turn runs
// in it. Codex's compaction is a task of its own that takes the place of a running turn instead of waiting for it,
// and the TUI refuses /compact mid-turn too. So a thread the node saw busy is refused, and one it saw idle is read from
// the app-server just before: a turn begun since the node last heard is not cut short. Refused, nothing is sent; it is
// never steered into the turn.
func (n *Node) compactCodex(ctx context.Context, id string) error {
	c, t, err := n.codexOwnerCtx(ctx, id)
	if err != nil {
		return codexOwnerRefusal(err, "仅查看")
	}
	busy := t.status == proto.StatusWorking || t.status == proto.StatusBlocked
	if !busy {
		var reply struct {
			Thread remoteThreadData `json:"thread"`
		}
		if err := c.wire.call(ctx, "thread/read", map[string]any{"threadId": t.id, "includeTurns": false}, &reply); err != nil {
			return refusal("codex_read_only", "没能读到会话在 app-server 上的状态，没有压缩："+err.Error(), nil)
		}
		busy = reply.Thread.Status.Type == "active"
	}
	if busy {
		return refusal("codex_compact_busy", "Codex 正在运行这一轮，等它结束再压缩；这次什么都没发", nil)
	}
	err = c.wire.call(ctx, "thread/compact/start", map[string]any{"threadId": t.id}, nil)
	var re *codexError
	if errors.As(err, &re) {
		if re.Code == -32601 || re.Code == -32602 { // an app-server without it, or that does not take it for this thread
			return refusal("codex_refused", re.Error(), nil)
		}
		return uncertain(re)
	}
	if err != nil {
		return uncertain(err)
	}
	n.logf("codex %s: compacting, as the user asked", short(id))
	n.notifyCodex()
	return nil
}
