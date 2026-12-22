package claude

import (
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// BgHost is the node capability surface the outside/bg Claude orchestration
// flows need. The node side implements it with a thin adapter over *Node; every
// method is a one-line delegation so the orchestration stays here. The
// interface is the inversion seam: this package never imports node.
type BgHost interface {
	// Predicates and the live process registry.
	LiveClaudes() []BgProc
	FindLiveClaudeBySessionID(id string) BgProc
	LiveClaudeForPID(pid int) (BgProc, bool)

	// Engine pane resolution.
	PaneEnvOfPID(pid int) map[string]string
	EnginePaneRefs(env map[string]string) []string
	PanesOfPID(pid int) []string
	HostKindEnabled(kind string) bool
	HostPaneReadable(pane string) bool
	AgentPane(id string) (pane string, isClaude bool, ok bool)
	PaneCaller(pane string) string
	PanePID(pane string) int
	ClaudeAgentInRefs(refs []string) bool
	GraceObserve(pid int, start string, now time.Time, grace, forget time.Duration) bool
	LastPane(id string) string
	PaneAgentMaps(id string) (current, otherSession, otherRuntime map[string]bool)
	ClaudeFileStart(start string) string

	// Permission-mode evidence.
	ReadVisiblePane(ctx context.Context, pane string) (string, error)
	MetaNow(path string, st os.FileInfo) BgMetaView
	LastTranscriptPermissionMode(path string, size int64) (string, time.Time)
	ProcessArgv(pid int) ([]string, error)
	ManagedSettingsFiles() []string
	ManagedSettingsDirs() [][]string
	ReadSettingsMode(f, cwd, home string) (defaultMode, bypassDisabled string, err error)
	Home() string
	CanBypass(pid int) bool
	PermissionClass(mode string) string
	TuiMode(text string) string
	TuiPromptingScreen(text string) bool
	SourceDeliveryMode(ctx context.Context) string

	// Delivery and interrupt.
	SaveImages(images []proto.Image) ([]string, error)
	AttachImages(text string, paths []string) string
	TranscriptPath(id string) string
	PendingOutsideAsk(c BgProc) bool
	HasOwnerDelivery(ctx context.Context) bool
	OwnerSetUserInput(ctx context.Context)
	OwnerSetRelayed(ctx context.Context, reason string)
	CcPluginSend(ctx context.Context, c BgProc, id, text string) (bool, string)
	CcPluginInterrupt(ctx context.Context, c BgProc, id string) bool
	MarkSendQueued(ctx context.Context)
	SendVoice(ctx context.Context) peer.Voice
	StopVoice(ctx context.Context) peer.Voice
	PeerSendAt(ctx context.Context, p peer.Peer, id, text, priority string) error
	PeerTaken(ctx context.Context, find func() string, offset int64, text string, wait time.Duration) bool
	AddHeldSend(ctx context.Context, id, text string, offset int64, at time.Time)
	PeerStopMessage() string
	PeerRelayStopMessage() string

	// Session projection.
	SetOutsideListed(listed map[string]bool)
	ClaudeProcHerdrSession(c BgProc) string
	HerdrSessionBlocked(name string) bool
	IsAssistantSessionIn(id string) bool
	KeptSessions() map[string]bool
	NoteHerdrSessionID(id, sess string)
	TranscriptPathIn(id string) string
	PassStat(path string) (os.FileInfo, error)
	Meta(path string, st os.FileInfo) BgMetaView
	ZeroMeta() BgMetaView
	LastUsed(m BgMetaView, st os.FileInfo) time.Time
	MapStatus(raw string) string
	ReadDesktopIndex() BgDesktopIndex
	DesktopTurnUnread(id string, idx BgDesktopIndex) bool
	ShownModel(id, model string) string
	CcPluginInput(id string, pid int) bool
	CcPluginSettingsCapable(id string, pid int) bool
	CcPluginPermissionsCapable(id string, pid int) bool
	CcPluginClassicPassedOver(id string, pid int) bool
	CcPluginsInterruptCapable(id string, pid int) bool
	ObservedEffort(id string) (level string, atMS int64, pid int)
	DialogOn(id, pane string) string
	ActiveAsk(id string) bool
	HasActivePermission(id string) bool
	HasOutsideAsk(id string) bool
	HeldHasRecords(id string) bool
	HeldHasConfirmed(id string, at time.Time) bool
	ReconcileHeld(id string, c BgProc)
	SetSessionContext(s *proto.Session, m BgMetaView)
	OrcaNote(id, first, path string)
	AgentIntroducedByEnv(env map[string]string, agent, id string) bool
	SetClaudeProcessWindow(s *proto.Session, env map[string]string)
	CurrentModesWithEffort(id string, m BgMetaView, level string, at time.Time) (mode, effort string)
	MetaPutActivity(s *proto.Session, m BgMetaView)
	MetaTurnErrSet(s *proto.Session, m BgMetaView)
	SetBackground(s *proto.Session, m BgMetaView)
	SetBackgroundWait(s *proto.Session)
	SubagentsInPass(id string) []proto.Subagent
	DecorateClaudeDesktop(s *proto.Session, idx BgDesktopIndex, projects map[string]string)
	DecorateIn(s *proto.Session)
	SettleDownstreamArchived(s *proto.Session)
	Untitled(s *proto.Session, m BgMetaView)
	Snippet(s string) string
}

// BgFlow is the moved outside/bg Claude orchestration: source classification,
// pane ownership, permission-mode reading, delivery/interrupt confirmation and
// the session projection. It shows effects through BgHost only.
//
// Placement context. These are Claude sessions that run where Persona has no
// terminal pane: a background session Claude's own daemon runs (/fork,
// /background: kind "bg"), one open in Claude's desktop app (entrypoint
// claude-desktop…), and claude in a terminal herdr, Orca, Tern or botmux do not
// run (entrypoint cli). Each writes sessions/<pid>.json with the open session,
// its status (busy/idle/shell/waiting) and, since Claude Code 2.1.29x, its peer
// inbox. They used to list as offline while they worked and a phone message was
// refused (a second claude --resume would write the same transcript); the node
// now lists every live one as running and sends through the inbox when usable,
// refusing with the reason when not — never starting a second claude.
//
// The phone cannot answer a question/permission prompt (those are on the
// computer), stop a turn (no Esc target) or open a terminal there. A claude in
// a pane of Persona's engines lists as before (its pane comes first); one whose
// pane variable names a pane no enabled engine lists with a claude falls through
// to the outside row after a short grace that lets an engine report a freshly
// started claude first.
//
// A parked interactive claude keeps its session with parkedJobId and shows
// Claude's agents view; the pane is not taken for that session. The agents view
// opens the job the session moved to, whose pane is the background job's and
// takes what is typed. On the agents list the pane stays the parked tab (idle);
// a message is never typed into that list.
type BgFlow struct {
	h BgHost
	// appSpare: the session is one the desktop app owns, so the app's own warm claude for it counts as its claude
	// (ForDesktopSession).
	appSpare bool
}

// NewBgFlow builds the orchestrator over a node host adapter.
func NewBgFlow(h BgHost) *BgFlow { return &BgFlow{h: h} }

// ForDesktopSession is the flow for a session the desktop app owns (its index or Persona's launcher names it). The app
// warms the claude of a session nothing has been typed in yet and keeps it marked spare until its first turn (#37657):
// for such a session OutsideClaude also finds that claude, so the app's send path can reach its inbox. Listing
// (OutsideSource) is unchanged, so unrelated warm spares stay off the list.
func (f *BgFlow) ForDesktopSession() *BgFlow { return &BgFlow{h: f.h, appSpare: true} }

// BgProc is the execution-package view of a live Claude process that runs
// outside Persona's panes. It is built by the node adapter from its process
// registry; every field stays unexported so this package never grows an
// exported-field record. The getters are the only surface the orchestration
// flows read.
type BgProc struct {
	pid                 int
	sessionID           string
	entrypoint          string
	cwd                 string
	name                string
	nameSource          string
	kind                string
	status              string
	statusUpdatedAt     int64
	parkedJobID         string
	jobID               string
	spare               bool
	startedAt           int64
	procStart           string
	messagingSocketPath string
	peerProtocol        int
	tmux                string
	dir                 string
}

// NewBgProc builds a BgProc from the process fields the outside/bg flows need.
func NewBgProc(
	pid int,
	sessionID, entrypoint, cwd, name, nameSource, kind, status string,
	statusUpdatedAt int64,
	parkedJobID, jobID string,
	spare bool,
	startedAt int64,
	procStart, messagingSocketPath string,
	peerProtocol int,
	tmux, dir string,
) BgProc {
	return BgProc{
		pid:                 pid,
		sessionID:           sessionID,
		entrypoint:          entrypoint,
		cwd:                 cwd,
		name:                name,
		nameSource:          nameSource,
		kind:                kind,
		status:              status,
		statusUpdatedAt:     statusUpdatedAt,
		parkedJobID:         parkedJobID,
		jobID:               jobID,
		spare:               spare,
		startedAt:           startedAt,
		procStart:           procStart,
		messagingSocketPath: messagingSocketPath,
		peerProtocol:        peerProtocol,
		tmux:                tmux,
		dir:                 dir,
	}
}

// Pid is the process id.
func (p BgProc) Pid() int { return p.pid }

// SessionID is the session the process has open.
func (p BgProc) SessionID() string { return p.sessionID }

// Entrypoint is how the process was launched.
func (p BgProc) Entrypoint() string { return p.entrypoint }

// Cwd is the process working directory.
func (p BgProc) Cwd() string { return p.cwd }

// Name is the chosen or derived display name.
func (p BgProc) Name() string { return p.name }

// NameSource says where Name came from.
func (p BgProc) NameSource() string { return p.nameSource }

// Kind is the process kind (interactive, bg, ...).
func (p BgProc) Kind() string { return p.kind }

// Status is the raw sessions/<pid>.json status.
func (p BgProc) Status() string { return p.status }

// StatusUpdatedAt is the status file's write time in Unix milliseconds.
func (p BgProc) StatusUpdatedAt() int64 { return p.statusUpdatedAt }

// ParkedJobID is the background job a parked interactive session moved to.
func (p BgProc) ParkedJobID() string { return p.parkedJobID }

// JobID is the background job id.
func (p BgProc) JobID() string { return p.jobID }

// Spare reports a warm process no session has claimed.
func (p BgProc) Spare() bool { return p.spare }

// StartedAt is the process start time in Unix milliseconds.
func (p BgProc) StartedAt() int64 { return p.startedAt }

// ProcStart is the start token that distinguishes a reused pid.
func (p BgProc) ProcStart() string { return p.procStart }

// MessagingSocketPath is the peer inbox socket path.
func (p BgProc) MessagingSocketPath() string { return p.messagingSocketPath }

// PeerProtocol is the peer wire protocol version.
func (p BgProc) PeerProtocol() int { return p.peerProtocol }

// Tmux is the tmux pane token Claude reports.
func (p BgProc) Tmux() string { return p.tmux }

// Dir is the sessions directory the status file lives in.
func (p BgProc) Dir() string { return p.dir }

// OutsideCapabilities decides the capability set and read-only reason for a
// Claude outside Persona's panes. Read is always granted; send is granted only
// when the peer inbox is one the node can reach. It is the pure decision core
// of the outside capability projection.
func OutsideCapabilities(c BgProc) (*proto.SessionCapabilities, string) {
	caps := &proto.SessionCapabilities{
		Read:         true,
		Modes:        proto.CanModes(false),
		QueueEdit:    proto.Bool(false),
		QueueSendNow: proto.Bool(false),
	}
	p, has := peer.NewPeer(c.pid, c.messagingSocketPath, c.peerProtocol, c.dir)
	switch {
	case has && peer.Reachable(p):
		caps.Send = true
		// A turn it runs, or a question it waits on, stops at a message of priority now.
		caps.Interrupt = c.status == "busy" || c.status == "waiting"
		return caps, ""
	case c.kind == "bg":
		return caps, proto.ReadOnlyClaudeBg
	case !has:
		return caps, proto.ReadOnlyClaudeNoInbox
	}
	return caps, proto.ReadOnlyClaudeInbox
}

// EngineEnvNames are the process-environment variable names that name each
// engine's pane. The node supplies its own constants so test overrides keep
// working.
type EngineEnvNames struct {
	herdrCore  string
	orca       string
	orcaLegacy string
	botmux     string
	tern       string
	rex        string
}

// NewEngineEnvNames builds the pane-variable name binding.
func NewEngineEnvNames(herdrCore, orca, orcaLegacy, botmux, tern, rex string) EngineEnvNames {
	return EngineEnvNames{
		herdrCore:  herdrCore,
		orca:       orca,
		orcaLegacy: orcaLegacy,
		botmux:     botmux,
		tern:       tern,
		rex:        rex,
	}
}

// EnginePaneRefs are the panes a process's engine pane variables name, rendered
// as the hosts write PaneIDs. envPane resolves the herdr session-qualified pane
// through the node host; the remaining bindings are the qualified host refs.
func EnginePaneRefs(env map[string]string, envPane func(func(string) string) string, names EngineEnvNames) []string {
	var out []string
	add := func(kind, id string) {
		if id != "" {
			out = append(out, host.PaneRef{Kind: kind, ID: id}.String())
		}
	}
	if p := envPane(func(name string) string { return env[name] }); p != "" {
		out = append(out, p) // herdr's pane ids are stored as they are, a named session's qualified
	}
	add(host.HerdrCore, env[names.herdrCore])
	add(host.Orca, env[names.orca])
	add(host.Orca, env[names.orcaLegacy])
	add(host.Botmux, env[names.botmux])
	add(host.Tern, env[names.tern])
	add(host.Rex, env[names.rex])
	return out
}

// PaneGraceSeen records when the outside-claude list first and last saw a
// claude process, with its start token so a reused pid is told apart.
type PaneGraceSeen struct {
	start string
	first time.Time
	last  time.Time
}

// NewPaneGraceSeen records the first sight of a process.
func NewPaneGraceSeen(start string, now time.Time) PaneGraceSeen {
	return PaneGraceSeen{start: start, first: now}
}

// Start is the process start token.
func (e PaneGraceSeen) Start() string { return e.start }

// First is when the process was first seen.
func (e PaneGraceSeen) First() time.Time { return e.first }

// Last is when the process was last seen.
func (e PaneGraceSeen) Last() time.Time { return e.last }

// ObservePaneGrace applies one claude-in-pane sighting to the per-pid book and
// reports whether the first sight is still inside grace. Entries not looked at
// for forget are pruned; a changed start token (pid reuse) restarts the clock.
// The map is owned by the node (its mutex stays there); this is the pure state
// transition.
func ObservePaneGrace(m map[int]PaneGraceSeen, pid int, procStart string, now time.Time, grace, forget time.Duration) bool {
	for p, e := range m { // gone (the list is rebuilt every second): forget it
		if now.Sub(e.last) > forget {
			delete(m, p)
		}
	}
	e, ok := m[pid]
	if !ok || e.start != procStart { // first seen, or the pid now belongs to another process
		e = NewPaneGraceSeen(procStart, now)
	}
	e.last = now
	m[pid] = e
	return now.Sub(e.first) < grace
}

// BgOutcome kinds for a moved send/interrupt flow. The node adapter turns each
// into the exact rpc error the callers and tests observe.
const (
	BgOutcomeOK          = "ok"
	BgOutcomeRefusal     = "refusal"
	BgOutcomeUncertain   = "uncertain"
	BgOutcomeHeld        = "held"
	BgOutcomeUnconfirmed = "unconfirmed"
)

// BgSendOutcome is the result of a moved outside send/interrupt flow. It carries
// no map payload: refusal data with pid is rebuilt by the node adapter so the
// sink package stays free of untyped string-map payloads.
type BgSendOutcome struct {
	handled    bool
	kind       string
	code       string
	message    string
	pid        int
	pidPayload bool
	cause      error
}

// NewBgSendOutcome builds an outcome.
func NewBgSendOutcome(handled bool, kind, code, message string, pid int, cause error) BgSendOutcome {
	return BgSendOutcome{handled: handled, kind: kind, code: code, message: message, pid: pid, cause: cause}
}

// Handled reports whether the flow claimed the delivery.
func (o BgSendOutcome) Handled() bool { return o.handled }

// Kind is one of the BgOutcome* constants.
func (o BgSendOutcome) Kind() string { return o.kind }

// Code is the peer/refusal code.
func (o BgSendOutcome) Code() string { return o.code }

// Message is the peer/refusal message.
func (o BgSendOutcome) Message() string { return o.message }

// Pid is the process id attached to a refusal payload.
func (o BgSendOutcome) Pid() int { return o.pid }

// PidPayload reports whether the node adapter must attach {"pid": ...} to the
// refusal data. Command refusals carry nil data; inbox refusals carry the pid.
func (o BgSendOutcome) PidPayload() bool { return o.pidPayload }

// Err is the underlying send error for an uncertain outcome.
func (o BgSendOutcome) Err() error { return o.cause }

// BgMetaView is the read surface of the node's quickMeta the projection and
// mode flows need. The node wraps its concrete metadata so this package never
// names the node type.
type BgMetaView interface {
	Title() string
	Model() string
	Surface() string
	Cwd() string
	First() string
	Queue() []string
	Wake() bool
	Loop() *proto.LoopInfo
	Goal() *proto.GoalInfo
	Plan() *proto.PlanInfo
	ModelFallback() *proto.ModelRefusal
	LastText() string
	AgentIntroduced() bool
	Mode() string
	ModeFromHead() bool
	ModeAt() time.Time
}

// BgDesktopIndex is the desktop index surface the projection reads.
type BgDesktopIndex interface {
	Archived(id string) bool
	Scheduled(id string) bool
}

// SendOutside sends text to a session a Claude outside Persona's panes has open,
// through its plugin or peer inbox. The node adapter translates the outcome into
// the exact rpc errors (including map payloads) the callers observe.
func (f *BgFlow) SendOutside(ctx context.Context, id, text string, images []proto.Image, wait, grace, forget time.Duration) BgSendOutcome {
	return f.SendOutsidePriority(ctx, id, text, images, "", wait, grace, forget)
}

// SendOutsidePriority is SendOutside with a priority the caller established from
// the transcript's full items. An empty priority uses the quick-metadata question
// check below.
func (f *BgFlow) SendOutsidePriority(ctx context.Context, id, text string, images []proto.Image, forced string, wait, grace, forget time.Duration) BgSendOutcome {
	c, ok := f.OutsideClaude(id, grace, forget)
	if !ok {
		return BgSendOutcome{}
	}
	pane := f.OutsidePane(c)
	slash := strings.HasPrefix(strings.TrimSpace(text), "/")
	if slash && (!CCPluginSafeSlash(text) || !f.h.HasOwnerDelivery(ctx) || forced != "" || pane != "" || len(images) > 0) {
		// Commands require native plugin owner input; the peer inbox and outside tmux route do not run them.
		return bgCommandRefusal()
	}
	if forced == "" && pane != "" && f.h.HasOwnerDelivery(ctx) {
		return BgSendOutcome{} // the owner's own words go through send's ordinary tmux-pane checks
	}
	if len(images) > 0 {
		paths, err := f.h.SaveImages(images)
		if err != nil {
			return NewBgSendOutcome(true, BgOutcomeUncertain, "", "", 0, err)
		}
		text = f.h.AttachImages(text, paths)
	}
	// A session waiting on a question it asked takes the message as its answer: at priority now it ends that wait and
	// runs the message; queued, it waits behind the question. A permission/dialog wait queues as before.
	var offset int64
	priority := forced
	if priority == "" {
		priority = peer.Next
	}
	if path := f.h.TranscriptPath(id); path != "" {
		if st, err := os.Stat(path); err == nil {
			offset = st.Size()
			if forced == "" && !slash && f.h.PendingOutsideAsk(c) {
				priority = peer.Now
			}
		}
	}
	// The owner's message goes in as their input through Persona's plugin when it has it; otherwise through the inbox.
	if f.h.HasOwnerDelivery(ctx) && forced == "" && priority == peer.Next {
		if ok, why := f.h.CcPluginSend(ctx, c, id, text); ok {
			log.Printf("send %s: claude %d (%s) took it as the user's input through Persona's plugin", id, c.pid, c.entrypoint)
			if c.status == "busy" || c.status == "waiting" {
				f.h.MarkSendQueued(ctx) // it runs when the turn ends
			}
			if now, ok := f.OutsideClaude(id, grace, forget); ok && f.h.MapStatus(now.status) == proto.StatusBlocked {
				if w, ok := ctx.Value(ComputerWaitKey{}).(*bool); ok {
					*w = true
				}
			}
			f.h.OwnerSetUserInput(ctx)
			return NewBgSendOutcome(true, BgOutcomeOK, "", "", 0, nil)
		} else {
			f.h.OwnerSetRelayed(ctx, why)
		}
	}
	if slash {
		// A missing, outdated or refusing plugin must not relay a command as text.
		return bgCommandRefusal()
	}
	p, has := peer.NewPeer(c.pid, c.messagingSocketPath, c.peerProtocol, c.dir)
	if !has {
		if pane != "" {
			return NewBgSendOutcome(true, BgOutcomeRefusal, peer.CodeUnsupported, peer.MsgNoInbox, 0, nil)
		}
		return BgSendOutcome{}
	}
	p = p.WithFromMode(f.PeerAttest(ctx, c, id))
	p = p.WithVoice(f.h.SendVoice(ctx)) // only the owner's own words read as the user's
	err := f.h.PeerSendAt(ctx, p, id, text, priority)
	var pe *peer.SendError
	if errors.As(err, &pe) {
		log.Printf("send %s: claude %d's inbox refused: %v", id, c.pid, err)
		return NewBgSendOutcome(true, BgOutcomeRefusal, pe.Code(), pe.Message(), c.pid, err).withPidPayload()
	}
	if f.h.PeerTaken(ctx, func() string { return f.h.TranscriptPath(id) }, offset, text, wait) {
		log.Printf("send %s: claude %d (%s) took it through its inbox (%s)", id, c.pid, c.entrypoint, priority)
		if now, ok := f.OutsideClaude(id, grace, forget); ok && priority == peer.Next && f.h.MapStatus(now.status) == proto.StatusBlocked {
			if w, ok := ctx.Value(ComputerWaitKey{}).(*bool); ok {
				*w = true
			}
		}
		return NewBgSendOutcome(true, BgOutcomeOK, "", "", 0, nil)
	}
	if err != nil {
		log.Printf("send %s: claude %d's inbox: %v", id, c.pid, err)
		return NewBgSendOutcome(true, BgOutcomeUncertain, "", "", 0, err)
	}
	if !p.Voice().Owner() {
		// Keep the hold notice with the record so the pane-less held card shows the reason and is projected once known.
		f.h.AddHeldSend(ctx, id, text, offset, time.Now())
	}
	if peer.HeldSeen(f.h.TranscriptPath(id), offset) {
		log.Printf("send %s: written to claude %d's inbox, not taken within %s: it holds it for approval at the computer", id, c.pid, wait)
		return NewBgSendOutcome(true, BgOutcomeHeld, "", "", 0, nil)
	}
	log.Printf("send %s: written to claude %d's inbox, not taken within %s (held or dropped there)", id, c.pid, wait)
	return NewBgSendOutcome(true, BgOutcomeUnconfirmed, "", "", 0, nil)
}

// InterruptOutside stops the turn through the inbox at priority now. handled is
// false for a session outside the cluster or one a tmux pane runs; a session at
// rest is a handled no-op.
func (f *BgFlow) InterruptOutside(ctx context.Context, id string, wait, grace, forget time.Duration) BgSendOutcome {
	c, ok := f.OutsideClaude(id, grace, forget)
	if !ok || f.OutsidePane(c) != "" {
		return BgSendOutcome{}
	}
	if f.h.HasOwnerDelivery(ctx) && c.status == "busy" && f.h.CcPluginInterrupt(ctx, c, id) {
		return NewBgSendOutcome(true, BgOutcomeOK, "", "", 0, nil)
	}
	p, has := peer.NewPeer(c.pid, c.messagingSocketPath, c.peerProtocol, c.dir)
	if !has {
		return NewBgSendOutcome(true, BgOutcomeRefusal, peer.CodeUnsupported, peer.MsgNoInbox, 0, nil)
	}
	if c.status != "busy" && c.status != "waiting" {
		return NewBgSendOutcome(true, BgOutcomeOK, "", "", 0, nil) // at rest: nothing to stop, nothing sent
	}
	var offset int64
	if st, err := os.Stat(f.h.TranscriptPath(id)); err == nil {
		offset = st.Size()
	}
	// The owner's Stop says the user pressed it; any other says Persona asked.
	p = p.WithVoice(f.h.StopVoice(ctx))
	stop := f.h.PeerStopMessage()
	if !p.Voice().Owner() {
		stop = f.h.PeerRelayStopMessage()
	}
	p = p.WithFromMode(f.PeerAttest(ctx, c, id))
	err := f.h.PeerSendAt(ctx, p, id, stop, peer.Now)
	var pe *peer.SendError
	if errors.As(err, &pe) {
		return NewBgSendOutcome(true, BgOutcomeRefusal, pe.Code(), pe.Message(), c.pid, err).withPidPayload()
	}
	if f.h.PeerTaken(ctx, func() string { return f.h.TranscriptPath(id) }, offset, stop, wait) {
		log.Printf("interrupt %s: claude %d took the stop through its inbox", id, c.pid)
		return NewBgSendOutcome(true, BgOutcomeOK, "", "", 0, nil)
	}
	if err != nil {
		return NewBgSendOutcome(true, BgOutcomeUncertain, "", "", 0, err)
	}
	if peer.HeldSeen(f.h.TranscriptPath(id), offset) {
		return NewBgSendOutcome(true, BgOutcomeHeld, "", "", 0, nil)
	}
	return NewBgSendOutcome(true, BgOutcomeUnconfirmed, "", "", 0, nil)
}

func bgCommandRefusal() BgSendOutcome {
	return NewBgSendOutcome(true, BgOutcomeRefusal, peer.CodeCommand, peer.MsgCommand, 0, nil)
}

func (o BgSendOutcome) withPidPayload() BgSendOutcome {
	o.pidPayload = true
	return o
}
