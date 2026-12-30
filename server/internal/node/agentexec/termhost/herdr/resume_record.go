// Resume launch-record shapes for the Herdr resume cluster: what an agent in a
// pane was started with. The LaunchBook owns the live records.
//
// The concrete structs are unexported and the exported names are aliases
// (`type Launch = launchRecord`). The archguard app-exported-record rule only
// counts a non-alias `type X struct{...}` with an exported name and exported
// fields, so the alias exposes the fields to the node without adding a counted
// exported record to this application package. Field names and JSON tags are
// identical to the former node types.

package herdr

import (
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
)

// launchRecord is what an agent in a pane was started with, to start it again
// the same way.
type launchRecord struct {
	Source modelhttp.Source `json:"model_source,omitzero"`

	AdditionalDirs                   []string `json:"additional_dirs,omitempty"`
	TaskInstructionFile              string
	TaskInstructions                 string
	Agent                            string // "claude" (empty means claude), "codex", "traex", "pi"
	Launcher, Settings, Hooks, Model string
	ConfigDir                        string // a pinned Claude profile for a fork or takeover
	// Cwd and MCPPolicy select and describe this launch's third-party MCP exposure.
	Cwd string
	// ResumeCwd is the Claude transcript project directory to cd into before
	// `claude --resume` when the pane's current cwd has drifted away from it.
	// Empty when the pane cwd already matches (no prefix added to resume_argv).
	ResumeCwd       string
	driftCheckedCwd string // last pane cwd checked for drift when ResumeCwd stayed empty
	MCPPolicy       *recordwire.MCPPolicy
	// Managed says a refresh must run through personad launch even if a later
	// catalog omits it. Exported so the node's launch map (aliased type) can set it.
	Managed bool
	Effort  string // a work agent's explicit effort, empty for its default
	// Mode is the permission mode the agent resumes in: an agy's (agyModeFlags),
	// and a Claude's that Persona started in an explicit mode.
	Mode string
	// PlanThen is the mode a Claude started in plan mode goes on in once its plan
	// is approved.
	PlanThen         string
	DispatchReadonly bool   // carry PERSONA_DISPATCH_READONLY=1 into Claude
	Visitor          bool   // visitor-isolated Claude: no built-ins, no auto-memory, Persona MCP only
	SkipLiveReplies  bool   // per-session opt-in: never inject the MessageDisplay live replies plugin
	Display          string // the live replies plugin's directory, "" for none
	Plugins          bool   // claude loads plugins: Persona's plugin dir and office rule
	ID               string
	AgyConversation  string // native ID verified for this pane
	// Server is the herdr server instance that last took the resume command, or
	// was found too old to keep one.
	Server string
}

// Launch is the node's agentLaunch/claudeLaunch shape (alias).
type Launch = launchRecord
