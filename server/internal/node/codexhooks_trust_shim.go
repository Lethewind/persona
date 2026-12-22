package node

import (
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhooks"
)

// The hooks/list wire entry shape and trust/doctor issue analysis live in
// agentexec/codex/codexhooks. The Codex remote RPC stays here (#33387, Wave 4).
func (c *codexRemote) codexHooksTrust(ctx context.Context) ([]codexhooks.HooksListEntry, error) {
	c.mu.Lock()
	wire, ready, userAgent, platformOs := c.wire, c.ready, c.userAgent, c.platformOs
	c.mu.Unlock()
	// claude-codex adapts Claude Code onto the Codex app-server protocol: its
	// hooks/list reads Claude's settings.json and it never loads CODEX_HOME/hooks.json
	// (Persona's Claude hooks are verified separately by the Claude doctor checks).
	if !ready || wire == nil || c.n != nil && codexhooks.IsClaudeCodexInit(userAgent, platformOs, "persona", c.n.Version) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, doctorDialTimeout)
	defer cancel()
	var reply struct {
		Data *[]codexhooks.HooksListEntry `json:"data"`
	}
	err := wire.call(ctx, "hooks/list", map[string]any{"cwds": []string{}}, &reply)
	var rpcErr *codexError
	if errors.As(err, &rpcErr) && rpcErr.Code == -32601 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if reply.Data == nil {
		return nil, fmt.Errorf("hooks/list: missing data")
	}
	return *reply.Data, nil
}
