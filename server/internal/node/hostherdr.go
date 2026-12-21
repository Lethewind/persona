package node

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Node shim for the CLASSIC Herdr cluster, driven by agentexec/termhost/herdr/classic.
// herdrHost wraps classic.Host, keeps the legacy lowercase c client field and promotes
// every host method so the registry, call sites and white-box tests compile unchanged;
// named-session/route/cache types are aliases. Process scan, PID-ns translation and the
// Windows PowerShell guard are injected ports.

// herdrHost wraps the moved classic.Host; c preserves the legacy client field node.go reads.
type herdrHost struct {
	classic.Host
	c *herdr.Client
}

// herdrSessions / herdrSession / herdrRoute / herdrSupportCache are the moved
// named-session tracker, its session, a resolved route and the support cache.
type (
	herdrSessions     = classic.Sessions
	herdrSession      = classic.Session
	herdrRoute        = classic.Route
	herdrSupportCache = classic.SupportCache
)

var (
	_ host.Host         = (*herdrHost)(nil)
	_ host.Watcher      = (*herdrHost)(nil)
	_ host.Launcher     = (*herdrHost)(nil)
	_ host.Streamer     = (*herdrHost)(nil)
	_ host.Controller   = (*herdrHost)(nil)
	_ host.FullClienter = (*herdrHost)(nil)
	_ host.Worktreer    = (*herdrHost)(nil)
)

// classicOptions adapts the node's package-level platform capabilities to the
// execution package's injected ports.
func classicOptions() []classic.Option {
	return []classic.Option{
		classic.WithProcLister(nodeHostProcLister),
		classic.WithClassifyPIDNS(classifyPeerPIDNS),
		classic.WithTranslatePIDs(translateHerdrPIDs),
		classic.WithTranslatePID(translateHerdrPIDChecked),
		classic.WithWindowsGuard(windowsClassicTerminalGuard),
	}
}

// wrapHerdrHost builds the node wrapper around a configured classic host,
// mirroring its client onto the legacy c field node.go reads.
func wrapHerdrHost(ch *classic.Host) *herdrHost {
	return &herdrHost{Host: *ch, c: ch.Client()}
}

// newHerdrHost is the herdr host on c, with the account's named sessions when
// c is the default server.
func newHerdrHost(c *herdr.Client, logf func(format string, args ...any)) *herdrHost {
	return wrapHerdrHost(classic.NewHost(c, classic.NewSessions(c, logf), classicOptions()...))
}

// herdrHosts is a registry holding only the herdr host on c (no named sessions,
// matching the historical constructor used by the registry and tests).
func herdrHosts(c *herdr.Client) *host.Registry {
	return host.NewRegistry(wrapHerdrHost(classic.NewHost(c, nil, classicOptions()...)))
}

// newTestHerdrHost builds a classic host for white-box tests with the node
// platform ports but no named sessions, optionally overriding the proc lister.
func newTestHerdrHost(c *herdr.Client, lister hostproc.Lister) *herdrHost {
	opts := classicOptions()
	if lister != nil {
		opts = append(opts, classic.WithProcLister(lister))
	}
	return wrapHerdrHost(classic.NewHost(c, nil, opts...))
}

// newTestHerdrHostNamed builds a classic host with an explicit named-session
// tracker (white-box tests construct the tracker directly).
func newTestHerdrHostNamed(c *herdr.Client, named *herdrSessions) *herdrHost {
	return wrapHerdrHost(classic.NewHost(c, named, classicOptions()...))
}

// Env variable names the host and its processes use.
const (
	herdrPaneEnv    = nodeclient.HerdrPaneEnv
	herdrSessionEnv = nodeclient.HerdrSessionEnv
	herdrSocketEnv  = nodeclient.HerdrSocketEnv
)

// herdrAgentEnv tells herdr which agent a pane runs.
const herdrAgentEnv = classic.HerdrAgentEnv

// Shared support caches: pointers to the classic singletons so node tests seed
// the same cache the Host probes.
var (
	observeSupport  = classic.ObserveSupport
	controlSupport  = classic.ControlSupport
	worktreeSupport = classic.WorktreeSupport
)

// errNoSuchSession is the sentinel for an id naming a session this node does
// not drive.
var errNoSuchSession = classic.ErrNoSuchSession

// --- node-side free-function wrappers over the moved classic builders -------

func herdrAgentName(kind string) string { return classic.HerdrAgentName(kind) }

func herdrAgentFor(launch host.Launcher, kind string) string {
	return classic.HerdrAgentFor(launch, kind)
}

func typedHerdrAgent(launch host.Launcher, kind string, shells ...string) string {
	return classic.TypedHerdrAgent(launch, kind, shells...)
}

func withHerdrAgent(agent, cmd string) string { return classic.WithHerdrAgent(agent, cmd) }

func takesAssign(shells ...string) bool { return classic.TakesAssign(shells...) }

func sessionLabel(session, label string) string { return classic.SessionLabel(session, label) }

const sessionLabelSep = classic.SessionLabelSep

func fromHerdrAgent(session string, a herdr.Agent) host.Agent {
	return classic.FromHerdrAgent(session, a)
}

func fromHerdrAgents(session string, agents []herdr.Agent) []host.Agent {
	return classic.FromHerdrAgents(session, agents)
}

func fromHerdrCreated(session string, c *herdr.Created) *host.Created {
	return classic.FromHerdrCreated(session, c)
}

func herdrProcessName(p herdr.Process) string { return classic.HerdrProcessName(p) }

func herdrPaneError(err error) error { return classic.HerdrPaneError(err) }

func normalizeHerdrAgent(name string) string { return classic.NormalizeHerdrAgent(name) }

func herdrUnnamedKey(k string) (string, bool) { return classic.HerdrUnnamedKey(k) }

func shellPromptHelper(cmd string) bool { return classic.ShellPromptHelper(cmd) }

func sameSocket(a, b string) bool { return classic.SameSocket(a, b) }

func isLastTabCloseError(err error) bool { return classic.IsLastTabCloseError(err) }

func layoutOf(ctx context.Context, c *herdr.Client, session string) (*host.Layout, error) {
	return classic.LayoutOf(ctx, c, session)
}

func waitUntil(ctx context.Context, done <-chan struct{}, until time.Time) {
	classic.WaitUntil(ctx, done, until)
}

func subscriptions(panes []string) []herdr.Subscription { return classic.Subscriptions(panes) }

func newHerdrSessions(own *herdr.Client, logf func(format string, args ...any)) *herdrSessions {
	return classic.NewSessions(own, logf)
}

// ownPane is a pane a hook, a CLI or a runtime sent — written as the default
// server sees it — as this node's herdr host writes it.
func (n *Node) ownPane(pane string) string {
	h, ok := n.hosts.Get(host.Herdr).(*herdrHost)
	if !ok || pane == "" || host.ParsePane(pane).Kind != host.Herdr {
		return pane
	}
	own := h.OwnSession()
	if own == "" {
		return pane
	}
	if bare, ok := strings.CutPrefix(pane, "@"+own+":"); ok && bare != "" {
		return bare
	}
	if strings.HasPrefix(pane, "@") {
		return pane
	}
	return herdr.PaneOf(pane, "", own)
}

// envPane is the herdr pane a process's environment names as this node's host
// writes it; "" when it names none.
func (n *Node) envPane(getenv func(string) string) string {
	return n.herdrPaneIn(getenv(herdrPaneEnv), herdr.EnvSession(getenv))
}

// herdrPaneIn is herdr's pane id pane of session as this node's host writes it.
func (n *Node) herdrPaneIn(pane, session string) string {
	own := ""
	if h, ok := n.hosts.Get(host.Herdr).(*herdrHost); ok {
		own = h.OwnSession()
	}
	return herdr.PaneOf(pane, session, own)
}
