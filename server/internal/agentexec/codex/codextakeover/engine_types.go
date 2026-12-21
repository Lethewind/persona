package codextakeover

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// WriterInfo is the leaf writer identity (PID + process start mark). The node
// codexWriter maps to this at the engine boundary.
type WriterInfo = writerInfo

type writerInfo struct {
	PID   int
	Start string
}

// NewWriterInfo builds a writer identity.
func NewWriterInfo(pid int, start string) WriterInfo { return WriterInfo{PID: pid, Start: start} }

// SourceInfo is the minimal codexSource shape the engine compares.
type SourceInfo = sourceInfo

type sourceInfo struct {
	Home   string
	Thread string
	Path   string
}

// Plan is the prepare result the commit phase authorizes. It embeds the proto
// capability row and carries the private handoff fields. The node keeps its own
// codexTakeoverPlan alias with the same JSON surface.
type Plan = plan

type plan struct {
	proto.CodexTakeover
	Token              string
	Cwd                string
	TranscriptPath     string
	ContinuationPrompt string

	id      string
	source  SourceInfo
	writers []WriterInfo
	expires time.Time
}

// NewPlan constructs a plan with its private handoff fields.
func NewPlan(state proto.CodexTakeover, token, cwd, transcript, continuation string, id string, src SourceInfo, writers []WriterInfo, expires time.Time) Plan {
	return Plan{
		CodexTakeover:      state,
		Token:              token,
		Cwd:                cwd,
		TranscriptPath:     transcript,
		ContinuationPrompt: continuation,
		id:                 id,
		source:             src,
		writers:            writers,
		expires:            expires,
	}
}

// ID returns the session id the plan was prepared for.
func (p Plan) ID() string { return p.id }

// Source returns the source identity captured at prepare time.
func (p Plan) Source() SourceInfo { return p.source }

// Writers returns the writer set captured at prepare time.
func (p Plan) Writers() []WriterInfo { return p.writers }

// Expires returns the plan deadline.
func (p Plan) Expires() time.Time { return p.expires }

// WithExpires returns a copy with a new deadline (test backdating).
func (p Plan) WithExpires(at time.Time) Plan { p.expires = at; return p }

// TakeoverPorts are all node-owned boundaries the prepare/commit engine needs.
// The alias-over-unexported shape keeps the library record-free.
type TakeoverPorts = takeoverPorts

type takeoverPorts struct {
	// Refusal builds the coded user-facing refusal for a stable key.
	Refusal func(key string) error
	// NewToken mints a plan token.
	NewToken func() string
	// Now returns the clock.
	Now func() time.Time
	// TTL is the plan lifetime.
	TTL time.Duration

	// Source resolves and authorizes the takeover source.
	Source func(id string) (SourceInfo, bool)
	// SourceMatches re-validates the source id against the registry mapping.
	SourceMatches func(id string, src SourceInfo) bool
	// Host selects an enabled terminal host; returns a host-bound context.
	Host func(ctx context.Context) (context.Context, error)
	// CanContinue reports whether a fresh continuation session is possible.
	CanContinue func(ctx context.Context) bool
	// SharedRemote reports a shared app-server for a home.
	SharedRemote func(home string) any
	// HasShared reports whether the shared remote is non-nil.
	HasShared func(home string) bool

	// StatMeta stats a transcript and returns its cwd.
	StatMeta func(path string) (cwd string, err error)
	// AppThread returns the desktop app row for a source.
	AppThread func(src SourceInfo) (cwd string, ok bool)
	// RefreshAppHistory refreshes the desktop history index.
	RefreshAppHistory func(id string) error
	// AppHistoryPath returns the desktop history transcript path.
	AppHistoryPath func(src SourceInfo) string

	// Row builds the capability row with all live facts.
	Row func(id string, src SourceInfo, transcriptPath string) *proto.CodexTakeover

	// Writers lists current writer processes.
	Writers func(src SourceInfo) ([]WriterInfo, error)
	// WriterLockHeld probes the thread writer lock.
	WriterLockHeld func(src SourceInfo) bool
	// LiveCannotQuit reports a live holder that cannot be gracefully quit.
	LiveCannotQuit func(id string) bool
	// TurnRunning reports an active turn for the source's transcript meta.
	TurnRunning func(src SourceInfo) bool
	// RemoteConnecting reports an app-server connection in progress.
	RemoteConnecting func(home string) bool
	// PrepareQuit preflights a graceful writer quit.
	PrepareQuit func(ctx context.Context, w WriterInfo) (func() error, error)
	// StopPreconfigured reports whether the node supplied a stop hook (the
	// prepare path only preflights when it will own the default stop).
	StopPreconfigured func() bool

	// Continuation renders the bounded continuation prompt.
	Continuation func(path string) (string, error)

	// Commit-time checks and effects.
	DesktopConflict   func(src SourceInfo) bool
	AppRunningNow     func(home string) (running, complete bool)
	SharedArgv        func(ctx context.Context, src SourceInfo) ([]string, error)
	HasLeadingEnvArg  func(argv []string, name string) bool
	StopWriter        func(ctx context.Context, w WriterInfo) error
	SettledTranscript func(ctx context.Context, path string) error
	RestoreArchived   func(ctx context.Context, id string) error
	CodexPath         func(id string) string
	ColdResume        func(ctx context.Context, remote any, id string, src SourceInfo, cwd string) error
	ColdSession       func(id string) *proto.Session
	LauncherFor       func(kind string) (any, error)
	WorkspaceFor      func(ctx context.Context, launch any, cwd string) (string, error)
	HomeArgv          func(argv []string, home string) []string
	ResumeCodex       func(ctx context.Context, launch any, id string, st SessionState, argv []string, prompt, ws, tabName string) error
	AgentPane         func(id string) (pane string, ok bool)
	WaitTakeover      func(ctx context.Context, id, pane string) error
	PutState          func(id string, st SessionState)
	SessionFor        func(id string) *proto.Session

	// DefaultHome and NodeHome for argv home canonicalization.
	DefaultHome   func() string
	NodeHome      func() string
	StartKind     func(ctx context.Context) string
	ResumeTabName func(id string) string

	// RemoteSpecID returns the cold-resume shared remote's spec id.
	RemoteSpecID func(remote any) string
	// ColdFallbackSession builds the synthetic cold session when no row exists.
	ColdFallbackSession func(id, thread, cwd, instanceID string) *proto.Session
}

// SessionState is the minimal resume state the engine persists; the node maps
// it to its sessionState struct. It is an alias over an unexported struct so the
// library adds no exported-field record.
type SessionState = sessionState

type sessionState struct {
	Launcher string
	Cwd      string
	Pane     string
}
