package views

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/proto"
)

// routineTools preserves order and always returns a non-nil list. With no
// verified grant, keep only tools common to both possible caller identities.
func routineTools(tools []proto.Tool, pageID string, allowed bool) []proto.Tool {
	if !allowed {
		return sessionauth.PageRoutineFallbackTools(tools)
	}
	out := make([]proto.Tool, 0, len(tools))
	for _, tool := range tools {
		if sessionauth.PageRoutineDeniedTool(tool.Name) {
			continue
		}
		if tool.Name == PageToolName {
			tool = pageRoutineTool(pageID)
		}
		out = append(out, tool)
	}
	return out
}

// pageRoutineAttested reports whether the node attested that the caller is a routine's run.
func pageRoutineAttested(ctx context.Context) bool {
	return sessionauth.PageRoutineAttested(ctx)
}

// PageRoutineIdentityFailure fails an attested routine explicitly. Other sessions receive a non-cacheable ordinary-agent
// tool list without the page-routine-dependent tools: no page access and no revision while their identity is unavailable.
// The filtering rule is shared with mcpdiscovery through sessionauth so both answer the same single truth.
func PageRoutineIdentityFailure(ctx context.Context, err error, tools []proto.Tool, language string) map[string]any {
	if sessionauth.PageRoutineAttested(ctx) {
		return map[string]any{"error": err.Error()}
	}
	return map[string]any{"tools": sessionauth.PageRoutineFallbackTools(tools), "tool_language": language}
}
