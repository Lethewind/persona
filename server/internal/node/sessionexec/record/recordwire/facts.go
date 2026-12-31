//persona:layer contract
package recordwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The types below are what one call tells the record store: values settled before the call, none of them kept by it.

// WorkspaceID names the terminal host's workspace a task's sessions share.
type WorkspaceID string

// AcceptedStart is what a runtime's accepted start says of its session; Runtime is the one that enforces read-only, if any.
type AcceptedStart struct {
	Launcher, Cwd, Model, Effort, InsteadModel, Runtime string
	TaskInstructions, TaskInstructionChannel            string
	HasTaskInstructions                                 bool
	Dispatch, Sandbox, Remote, KeepDefaultModel         bool
}

// Reservation is an asynchronous start as it is answered: nothing runs yet, so it names no pane.
type Reservation struct {
	Launcher, Cwd, Model          string
	Visitor                       bool
	TaskID                        assistantwire.TaskID
	WorkspaceID                   WorkspaceID
	WorkspaceHost, WorkspaceLabel string
}

// StartTask is the task a terminal start works on. Workspace is asked as the record is written: the tab may move to
// another workspace while it opens.
type StartTask struct {
	ID        assistantwire.TaskID
	Label     string
	Adopted   bool
	Workspace func() string
}

// StartHost is where a terminal start put its Agent, as its host proved it before the record is written.
type StartHost struct {
	Pane, TaskHost   string
	Task             *StartTask // nil without one
	Owner            *OrcaTerminal
	Backend, Adopted bool // Adopted: the user's pane, not a tab the start opened
	Tabbed           bool // the host shows the pane in a tab, which is Persona's when the start opened it
	// SwitchedFrom is set when a switch from another engine starts the session, with the conversation's earlier stretches.
	SwitchedFrom bool
	Legs         []proto.EngineLeg
}

// TerminalExecution is the model a terminal start runs with.
type TerminalExecution struct {
	Model, Effort, Fingerprint, ServiceTier string
	ConfigDir, TaskInstructions             string
	Visitor, Readonly                       bool
}

// ClaudeStart is what a Claude start settled before it had a tab.
type ClaudeStart struct {
	Effort, Mode, PlanThen, InstructionFile, InstructionChannel string
	ExplicitMode, Readonly, Visitor, SkipLiveReplies            bool
	Policy                                                      *MCPPolicy
}

// CodexStart is what a Codex start settled before its thread was known. Mode and PlanThen are the ones its record keeps.
type CodexStart struct {
	Mode, PlanThen string
	Began          time.Time
	Dedicated      bool // its task instructions have a channel of their own
}

// SwitchTarget is what an engine switch carries to the session it moves the conversation to.
type SwitchTarget struct {
	Legs             []proto.EngineLeg
	DispatchReadonly bool
	Boundary         *proto.BoundaryConstraints
	// Model and Effort fill a target that has none; empty when the target's engine keeps its own.
	Model, Effort string
}

// SwitchStart is the session an engine switch started and has no record of.
type SwitchStart struct {
	Pane, Launcher, Cwd, Model, Effort, Mode string
	Legs                                     []proto.EngineLeg
	Readonly                                 bool
	Boundary                                 *proto.BoundaryConstraints
	StartedAt                                time.Time // of the parked session it resumed, zero for a new one
	Instructions, InstructionChannel         string
}

// SwitchLeg is the durable Antigravity conversation a switch came from.
type SwitchLeg struct {
	Launcher, Cwd, Model, Effort, Mode string
	Readonly                           bool
	Boundary                           *proto.BoundaryConstraints
	StartedAt                          time.Time
}

// SendOrigin is where a send's conversation comes from.
type SendOrigin struct {
	Origin                 string
	Known, Visitor, Router bool
}

// SendExecution is what an assistant's process is started with, as far as its record keeps it.
type SendExecution struct {
	Model, Fingerprint, Effort, ConfigDir     string
	Origin                                    string
	OriginKnown, Visitor, Router, Supervision bool
	IsMain, IsLeader, FollowsSetting, Strict  bool
	PersistedModel                            bool
	MainCompactWindow                         int
	Policy, Style, Prompt                     string
	Role                                      assistantwire.SupervisionRole
}

// RuntimePolicy is the instructions a runtime conversation goes by, for one that takes them (Supported).
type RuntimePolicy struct {
	Policy, Style, Prompt        string
	Role                         assistantwire.SupervisionRole
	Supported, RoleKnown, Router bool
}

// GuestKind is what a guest conversation is for: "guest", "meeting" or the kind an extension names.
type GuestKind string

// GuestTools is a guest conversation's kind and the only tools it has.
type GuestTools struct {
	Kind  GuestKind
	Tools []string
}

// RuntimeSend is what is known of a runtime conversation before a message goes to it.
type RuntimeSend struct {
	Launcher, ReadonlyLauncher, Cwd string
	RequestedID                     wireids.SessionID // what a new conversation was asked for as
	StartOp                         string
	ReadonlyRuntime                 string // the runtime that keeps a new conversation read-only
	From                            SendOrigin
	Policy                          RuntimePolicy
	Guest                           *GuestTools
	Started, Known, Degraded, Main  bool
	Remote, RemoteBefore            bool
	Agy, Sandboxed                  bool // with ReadonlyRuntime
	HasInput, Strict                bool
	KeepOrigin                      bool // until the message is delivered: a failed send changes no origin
}

// ForkSource is the source record's immutable facts a fork copies. It is sampled once at the call.
type ForkSource struct {
	Launcher, Cwd, Model, Fingerprint, Effort, Config, Origin string
	AppMode, AppEffort, Supervision, Style                    string
	Role                                                      assistantwire.SupervisionRole
	Known, Follows, Explicit, Dispatch                        bool
}

// ForkLimits are the restrictions a fork starts with.
type ForkLimits struct {
	Boundary *proto.BoundaryConstraints
	Policy   *MCPPolicy
}

// ForkProfile is what the caller resolved for a branch on its own terminal profile.
type ForkProfile struct {
	Launcher, Cwd, Config, Model, Mode, Effort string
}

// RuntimeFork is what a runtime reported of the assistant conversation it forked itself.
type RuntimeFork struct {
	Launcher, Cwd, Model, Binding string
	Enforced, Sandbox, Remote     bool
}

// RuntimeModel is a model change a runtime took: what was asked for and what it says it runs. A default alias is "",
// so Asked says whether a model was named at all. Readback says its report is the conversation's state, which goes
// before what was asked.
type RuntimeModel struct {
	Readback, Asked                 bool
	RequestedModel, RequestedEffort string
	Model, Effort                   string
}

// VisitorStart is a visitor's session as its program was started. Process is where Pi runs it.
type VisitorStart struct {
	Launcher, Cwd, Engine, Process string
	Began                          time.Time
}

// StoppedChoice is a settings change of a Claude conversation that does not run.
type StoppedChoice struct {
	Mode, PrevMode, Effort      string
	RequestedModel, StoredModel string
	ModeAt                      int64
}

// AssistantLaunch is a conversation and what its process was started with, for a record that names no launch.
type AssistantLaunch struct {
	ID            wireids.SessionID
	Cwd, Launcher string
}
