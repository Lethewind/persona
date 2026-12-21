package rulebooks

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistant/platform"
)

// ReadToolName is the read-only managed-rulebooks tool this module answers. Its description and schema stay in
// internal/prompts (mcp/decisions) and its name stays in package assistant's frozen tool list; the kernel module
// only answers it, behind the checks package assistant runs on every call.
const ReadToolName = "rulebook_read"

// Module is the managed rulebooks as a module of the assistant's kernel ("rulebooks"): it answers rulebook_read
// through the same Component the settings and routes use, and registers the loop that materializes the copies a
// computer keeps. The component and its narrow Host are unchanged; the module only adapts the kernel slots.
type Module struct{ c *Component }

// NewModule is the kernel module for c.
func NewModule(c *Component) Module { return Module{c: c} }

// Name is the module's name in the kernel.
func (Module) Name() seam.ModuleName { return seam.NewModuleName("rulebooks") }

// Register registers rulebook_read and the rulebook-view loop. The caller's identity, visibility and owner check
// are still the root's before the call reaches the kernel; the answer here only reads the books.
func (m Module) Register(k seam.Kernel) {
	k.Tool(seam.NewTool(ReadToolName, m.answerRead))
	k.Loop(seam.NewLoopName("rulebook-views"), m.c.ViewLoop)
	if m.c.advisor != nil {
		k.Loop(seam.NewLoopName("rulebook-advisor"), m.c.auditLoop)
	}
}

// answerRead adapts the tool's raw arguments to Component.ToolRead. The model-tool entry tags the caller's machine
// and conversation on the context (platform.WithToolCaller, set by the root's withToolCaller); a hub-internal call
// carries none, exactly as the central dispatch's machine/session arguments did before the move.
func (m Module) answerRead(ctx context.Context, args json.RawMessage) (string, error) {
	machine, session := platform.ToolCallerFromContext(ctx)
	return m.c.ToolRead(ctx, machine, session, args, time.Now())
}
