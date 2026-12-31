package taskworkspace

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// authorizeReadCall verifies the tool call is the live lead seat of direction before returning its board. The lead
// authority is the same one the retired write tools required; reads stay behind the same fail-closed seat check.
func (s *okrStore) authorizeReadCall(ctx context.Context, call modapi.ToolCall, direction string) error {
	if direction == "" {
		return okrInvalidf("direction id is required")
	}
	if s.lead == nil {
		return fmt.Errorf("%w: no authoritative direction seat is available", errOKRForbidden)
	}
	if _, err := s.lead.AuthorizeDirectionLead(ctx, call, modapi.WorkspaceDirectionID(direction)); err != nil {
		return fmt.Errorf("%w: %w", errOKRForbidden, err)
	}
	return nil
}

func okrTools(store *okrStore, prompts modapi.PromptPort) []modapi.MCPTool {
	return []modapi.MCPTool{
		workspaceTool(prompts, "workspace_okr_get", func(ctx context.Context, call modapi.ToolCall, _ string, in okrwire.DirectionQuery) (modapi.ToolResult, error) {
			if err := store.authorizeReadCall(ctx, call, string(in.DirectionID)); err != nil {
				return modapi.ToolResult{}, err
			}
			return toolWorkspaceResult(store.board(ctx, in))
		}),
	}
}
