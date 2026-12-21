package modelswitch

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

// sessionView is the subset of the node session record the switch planners read.
type sessionView struct {
	Launcher      string
	Cwd           string
	Model         string
	ModelSource   modelhttp.Source
	PlanThen      string
	EngineHistory []proto.EngineLeg
}

// SessionView is the exported alias of sessionView.
type SessionView = sessionView

// probeView is the launcher argument/environment probe the config-dir decision reads.
type probeView struct {
	Agent string
	Args  []string
	Env   map[string]string
	Shell map[string]string
	Unset []string
}

// ProbeView is the exported alias of probeView.
type ProbeView = probeView

// busyView is the activity classification the engine-busy decision reads.
type busyView struct {
	Agent         host.Agent
	AgentStatus   string
	Live          bool
	Starting      bool
	InFlight      bool
	WorkSent      bool
	CodexTurn     string
	CodexTurnOK   bool
	CodexTurnOver bool
}

// BusyView is the exported alias of busyView.
type BusyView = busyView

// PlanHost is the narrow node kernel surface the engine/launcher planning and
// parked-session decisions need. The node root binds it with one adapter; the
// leaf never imports internal/node.
type PlanHost interface {
	// Session and live-agent reads.
	Session(id string) (SessionView, bool)
	OwnLauncher(id string) (string, bool)
	Agent(id string) (host.Agent, bool)
	SwitchSession(ctx context.Context, id string, engine bool) (host.Agent, host.Host, host.PaneRef, error)
	TranscriptPath(id string) string
	TranscriptCwd(path string) string

	// Launcher discovery and classification.
	AgentKindOf(name, given string) string
	Launchers(ctx context.Context, refresh ...bool) ([]proto.Launcher, error)
	EnsureManaged(ctx context.Context, name string) error
	KnownLauncher(ctx context.Context, name string) bool
	RuntimeEngineID(name string) string
	LauncherModelsAgent(ctx context.Context, name, agentType string) string
	LauncherRemoteAgent(name string) bool
	ResolveFamily(ctx context.Context, launcher string) (string, error)
	ManagedLauncher(name string) (proto.ManagedLauncher, bool)
	CachedLauncherModel(name string) string
	LauncherProbeView(ctx context.Context, name string) (ProbeView, error)
	LauncherClaudeDir(ctx context.Context, launcher string) (string, bool)
	SwitchModel(launcher, cwd, dir string, known bool) (string, bool)
	CheckSwitchConfigDir(id, launcher, dir string, known bool) error

	// Codex-specific reads (cwd resolution stays in the root's registry/meta).
	CodexLauncher(ctx context.Context, launcher string) ([]string, bool)
	CodexFunctionLauncher(ctx context.Context, launcher string, probe bool) error
	LauncherModelCheck(ctx context.Context, name, model string) (string, error)
	CodexCwd(id string) string
	CodexResumable(ctx context.Context, id string) bool
	CodexResumeLauncher(ctx context.Context, launcher string) string

	// Antigravity-specific reads. AgyPresence reports whether the conversation
	// brain is gone and whether another process/claim holds it open.
	AgyRootFor(conversation string) string
	AgyPresence(dir, conversation string) (gone, held bool)
	AgyPaneStartModel(ctx context.Context, launcher, model, effort string) (string, error)

	// Codex resume bookkeeping: CodexResumeRecent reports a resume started inside
	// the hold window.
	CodexResumeRecent(id string) bool

	// Busy/activity classification.
	BusyView(ctx context.Context, id string, now time.Time) BusyView
	SwitchBusy(ctx context.Context, id string) string
	RefreshHosts(ctx context.Context) error
	OpenElsewhereRefusal(id string) error
	PlanThenSafe(id string) string
	OffLauncherSafe(id string) bool

	// Runtime route classification for the modes/effort compatibility check.
	RuntimeAssistant(id string) bool
	RuntimeRoute(route proto.SessionRouteRef) (targetID, routeLauncher string, resolved bool)
	RuntimeBelongs(id string) bool

	Logf(format string, args ...any)
}
