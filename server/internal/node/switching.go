package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// Moving a running agent to another launcher, another CLI or a mode no key reaches is sessionexec/switchflow's. Here is
// what this connection answers it: where a session runs, which CLI answers for it, and its terminals.

// books are what sessions wait with across hub connections: a resident node's, shared by its Nodes (attach.go), else
// this Node's own.
func (n *Node) books() *resident.Books {
	if n.carriedBooks != nil {
		return n.carriedBooks
	}
	return &n.ownBooks
}

// switching carries out this connection's switches.
func (n *Node) switching() switchflow.Flow { return n.switchingFor(sendOpts{}) }

// switchingFor is switching inside the send of a message with opts.
func (n *Node) switchingFor(opts sendOpts) switchflow.Flow {
	b := n.books()
	flow := switchflow.New(b.Switches(), b.Picks(), n.state, &n.panes, n.execution(), switchSessions{n}, switchTerminals{n, opts},
		switchConnection{n}, stopWait, n.logf)
	return flow.WithEdits(modelpool.NewTerminalEdits(terminalEditPort{n}, flow, b.Picks(), switchflow.MaxAge))
}

// switchConnection is what this connection's list shows of a switch.
type switchConnection struct{ n *Node }

func (c switchConnection) NotifySessions()                     { c.n.notifySessions() }
func (c switchConnection) NotifySessionsSoon() <-chan struct{} { return c.n.notifySessionsSoon() }
func (c switchConnection) NoteModes(id, mode, effort string)   { c.n.noteModes(id, mode, effort) }

// NoteSwitchedModel shows the model picked until a reply names one; not a model picked on the old launcher.
func (c switchConnection) NoteSwitchedModel(id string, ps proto.PendingSwitch) {
	n := c.n
	n.mu.Lock()
	n.settings.ClearModelPick(id) // a switch typed into the old launcher's process is not this one's
	n.mu.Unlock()
	if ps.Model != "" {
		n.noteModel(id, ps.Model, n.transcriptModel(id))
	}
}

// switchTerminals are this computer's terminals, for a switch inside the send of a message with opts.
type switchTerminals struct {
	n    *Node
	opts sendOpts
}

func (t switchTerminals) Refresh(ctx context.Context) { _ = t.n.refreshHosts(ctx) }

func (t switchTerminals) Dir(ctx context.Context, pane string) string {
	p, err := t.n.listedPane(ctx, pane)
	if err != nil {
		return ""
	}
	return paneDir(p)
}

func (t switchTerminals) Quit(ctx context.Context, id, pane string, before func() error) (bool, error) {
	return t.n.quitAgentChecked(ctx, id, pane, before)
}

func (t switchTerminals) Ready(ctx context.Context, pane, agent string, again bool) error {
	opts := t.opts
	if again {
		opts = sendOpts{}
	}
	return t.n.checkPaneFor(ctx, pane, agent, opts)
}

// Front is the pane session id's agent runs in, with Claude Code's question about its usage limit out of the way: the
// switch moves it off that limit.
func (t switchTerminals) Front(ctx context.Context, id string) (string, error) {
	pane, err := t.n.paneFor(ctx, id)
	if err == nil {
		t.n.leaveLimitQuestion(ctx, id, pane)
	}
	return pane, err
}

func (t switchTerminals) StartAt(ctx context.Context, site switchflow.Site, shells []string) context.Context {
	a := site.Agent()
	return withAdoptedPane(withStartHost(ctx, site.Host().Kind()), &host.Created{SlotID: a.TabID, SpaceID: a.WorkspaceID, Pane: site.Ref()}, shells)
}

func (t switchTerminals) MoveTab(ctx context.Context, site switchflow.Site, from, to string) {
	n := t.n
	n.mu.Lock()
	mark := n.personaTabLocked(n.panes.View(), site.Agent())
	n.mu.Unlock()
	if launch, ok := site.Host().(host.Launcher); ok && mark == from {
		n.markPersonaTab(ctx, launch, site.Ref(), to)
	}
}

// switchSessions says of this connection's sessions what a switch asks.
type switchSessions struct{ n *Node }

func (s switchSessions) CLI(agent string) switchflow.CLI {
	cli := s.n.cli(agent)
	source, _ := cli.(switchflow.Source)
	target, _ := cli.(switchflow.Target)
	relaunch, _ := cli.(switchflow.Relauncher)
	restart, _ := cli.(switchflow.Restarter)
	name := cmp.Or(agent, "claude")
	return switchflow.NewCLI(name, modelswitch.EngineName(name), source, target, relaunch, restart)
}

// LauncherModel is the model launcher names for itself, as its list says.
func (s switchSessions) LauncherModel(launcher string) string {
	l, ok := s.n.managed.Launcher(launcher)
	model := l.Model
	if !ok {
		model = mprobe.DefaultDiscovery.ModelOf(launcher)
	}
	if !proto.ValidModelID(model) {
		return ""
	}
	return model
}

func (s switchSessions) StartMode(to, mode string, readonly bool) string {
	return secgate.EngineSwitchMode(to, mode, readonly)
}

func (s switchSessions) Starting(id string) bool {
	r := s.n.starts.get(id)
	return r != nil && r.ended.IsZero()
}

// engineOf is the CLI a live agent is switched from ("claude", "codex", "agy"), "" for an agent no switch leaves; an empty
// agent field is Claude Code, as the apps take it.
func (n *Node) engineOf(a host.Agent) string { return switchSessions{n}.CLI(a.Agent).Name() }

// plainCLI has the answers two of the CLIs a switch leaves or moves to share.

func (plainCLI) VerifyOwn(context.Context, string) error         { return nil }
func (plainCLI) CheckBack(context.Context, string, string) error { return nil }
func (plainCLI) RanWith(_ string, prev record.View) switchflow.Ran {
	return switchflow.NewRan(prev.AppMode(), "", nil, "")
}
func (plainCLI) Departure(id, _ string) (leg, native string)              { return id, "" }
func (plainCLI) Left(*switchflow.Move)                                    {}
func (plainCLI) Unseen(*switchflow.Move, string)                          {}
func (plainCLI) RecordedAs(*switchflow.Move) (model, effort, mode string) { return "", "", "" }
func (plainCLI) AcceptedModel(*switchflow.Move, string)                   {}
func (plainCLI) RecordIn(_, parked string) string                         { return parked }

// recorded is the launcher session id's record names (Persona started or resumed it), else engine, not known.
func (c plainCLI) recorded(id, engine string) (string, bool) {
	if st, ok := c.n.state.Get(id); ok && st.Launcher() != "" {
		return st.Launcher(), true
	}
	return engine, false
}

// runtimeTerminal is a CLI whose launchers may start it in a terminal pane although a runtime has them too.
type runtimeTerminal interface {
	runsInTerminal(ctx context.Context, launcher string) bool
}

// LauncherCLI is the agent launcher runs, for a pick (launcherModes): one this computer has, not a runtime's
// (except the Antigravity CLI, which runs in a terminal pane when discovered alongside its companion).
func (s switchSessions) LauncherCLI(ctx context.Context, launcher string) (string, error) {
	n := s.n
	rid, err := n.launcherRuntime(ctx, launcher)
	if err != nil {
		return "", err
	}
	if t, ok := n.cli(rid).(runtimeTerminal); rid != "" && (!ok || !t.runsInTerminal(ctx, launcher)) {
		return "", refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s belongs to a runtime", launcher), nil)
	}
	return n.launcherModelsAgent(ctx, launcher, ""), nil
}

// launcherRuns refuses launcher when it cannot start engine to on this computer.
func (n *Node) launcherRuns(ctx context.Context, launcher, to string) error {
	agent, err := switchSessions{n}.LauncherCLI(ctx, launcher)
	if err == nil && agent != to {
		err = refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s runs %s, not %s", launcher, agent, modelswitch.EngineName(to)), nil)
	}
	return err
}

// launcherRuntime is the runtime launcher belongs to ("" for none), once it is known to be on this computer. Checked in
// this order so no word that is not a launcher is ever run by a probe.
func (n *Node) launcherRuntime(ctx context.Context, launcher string) (string, error) {
	if !shellcmd.NameRe.MatchString(launcher) {
		return "", fmt.Errorf("invalid launcher %q", launcher)
	}
	if err := n.ensureManaged(ctx, launcher); err != nil {
		return "", err
	}
	if !n.knownLauncher(ctx, launcher) {
		return "", refusal(proto.CodeSwitchLauncherMissing, fmt.Sprintf("launcher %s is not on this computer", launcher), nil)
	}
	if h, _ := n.startRuntime(launcher); h != nil {
		return h.id(), nil
	}
	return "", nil
}

// terminalNow is session id's agent as its host shows it now, and whether it is being started, by itself or a switch.
func (n *Node) terminalNow(ctx context.Context, id string) (a host.Agent, live, starting bool) {
	_ = n.refreshHosts(ctx)
	a, live = n.agent(id)
	return a, live, n.switching().Starting(id)
}

// paneNamed is a terminal CLI whose live rows may go by another id than a UUID (Antigravity's conversation or pane).
type paneNamed interface{ rowsNamedByPane() }

// validSwitchID reports whether id is a valid session identifier for launcher/engine switching: a UUID (Claude Code,
// Codex) or a live terminal row of a CLI that names them by the pane (paneNamed).
func (n *Node) validSwitchID(id string) bool {
	if validID(id) {
		return true
	}
	a, live := n.agent(id)
	_, ok := n.cli(a.Agent).(paneNamed)
	return live && ok
}

// checkRuntimeModesLauncher checks the launcher echoed by a session.modes request on a runtime route, including
// runtime-backed assistant conversations. An explicit terminal or app-server route keeps its own launcher handling.
func (n *Node) checkRuntimeModesLauncher(ctx context.Context, id, launcher, from string, route proto.SessionRouteRef) (bool, error) {
	in := modelswitch.RuntimeModeInput{RuntimeAssistant: n.runtimeAssistant(id), RouteKind: route.Kind}
	if !in.RuntimeAssistant {
		switch route.Kind {
		case proto.SessionRouteAppServer, proto.SessionRouteTerminal:
			// pure decision returns handled=false
		case proto.SessionRouteRuntime:
			rh, targetID, ok := n.runtimeForRoute(route)
			if !ok {
				return true, routeUnavailable(route)
			}
			in.RouteResolved, in.TargetID = true, targetID
			row, _ := rh.row(targetID)
			in.RouteLauncher = row.Launcher
			id = targetID
			if st, ok := n.state.Get(id); ok && st.Launcher() != "" {
				in.RecordLauncher = st.Launcher()
			}
		default:
			_, _, in.BelongsKnown = n.runtimes.belongs(id)
		}
	}
	if in.RecordLauncher == "" {
		if name, known := n.ownLauncher(id); known {
			in.OwnLauncher, in.OwnKnown = name, true
		}
	}
	handled, code, reason := modelswitch.RuntimeModeDecision(in, launcher, from)
	if !handled {
		return false, nil
	}
	if code == "route_unavailable" {
		return true, routeUnavailable(route)
	}
	if code == proto.CodeLauncherIncompatible {
		return true, refusal(code, i18n.T(i18n.From(ctx), "rpc-errors.runtime_launcher_switch_unsupported"),
			map[string]any{"delivered": "none", "reason": reason})
	}
	if code == proto.CodeSwitchStale {
		return true, refusal(code, reason, map[string]any{"delivered": "none"})
	}
	return true, nil
}

// launcherModes is session.modes with a launcher (from: the launcher the client saw the session on). handled false goes
// on as a request without one: the session's own launcher was named, with a model, mode or effort beside it.
func (n *Node) launcherModes(ctx context.Context, id, launcher, from, model, mode, effort string) (handled, changed bool, err error) {
	if !n.validSwitchID(id) {
		return true, false, fmt.Errorf("invalid session id %q", id)
	}
	// What the request changes must not be overwritten by the hub's copy of the record still on its way (#5510).
	if err := n.awaitStateLoaded(ctx); err != nil {
		return true, false, err
	}
	picked, err := n.switching().Pick(ctx, id, strings.TrimSpace(launcher), strings.TrimSpace(from), model, effort)
	if err != nil {
		return true, false, err
	}
	if !picked.Waits() {
		return model == "" && mode == "" && effort == "", picked.Changed(), nil
	}
	if mode != "" {
		if err := n.setModes(ctx, id, mode, ""); err != nil {
			picked.Undo()
			return true, false, err
		}
	}
	return true, true, nil
}

// Held says what has session id here.
func (s switchSessions) Held(id string) switchflow.Held {
	n, held := s.n, 0
	guest, _, _, _, _ := n.guests(nil).Resolve(id, "")
	h, _, known := n.runtimes.belongs(id)
	_, unread := n.terminalOnly(id)
	for fact, is := range map[int]bool{
		switchflow.HeldByAssistant: n.isAssistantSession(id) || n.runtimeAssistant(id),
		switchflow.HeldByGuest:     guest,
		switchflow.HeldByVisitor:   n.sessionFlags().Visitor(id),
		switchflow.HeldByAppServer: n.externalCodex(id),
		switchflow.HeldAsCodex:     n.codexPath(id) != "",
		switchflow.HeldAsTraex:     n.traexPath(id) != "",
		switchflow.HeldByRuntime:   h != nil || known,
		switchflow.HeldUnread:      unread,
	} {
		if is {
			held |= fact
		}
	}
	return switchflow.NewHeld(held)
}

// Site is the pane session id's agent runs in, and its terminal host, which must be one that starts agents there itself.
func (s switchSessions) Site(ctx context.Context, id string) (switchflow.Site, error) {
	n, none := s.n, switchflow.Site{}
	pane, err := n.paneFor(ctx, id)
	if err != nil {
		return none, n.noPaneForModes(id)
	}
	a, live := n.agent(id)
	if !live {
		h, _, hostErr := n.paneHost(pane)
		if hostErr != nil || h.Kind() == host.Tmux {
			return none, n.noPaneForModes(id) // a claude in a terminal Persona does not drive
		}
		p, paneErr := n.listedPane(ctx, pane)
		if paneErr != nil {
			return none, n.noPaneForModes(id)
		}
		if sid := p.SessionID(); sid != "" && sid != id {
			return none, n.noPaneForModes(id)
		}
		proc := n.liveClaudeProcessInfo(ctx, id)
		if !proc.Known() || (proc.Pane() != "" && proc.Pane() != pane) {
			return none, n.noPaneForModes(id)
		}
		a = host.Agent{
			PaneID:      pane,
			TabID:       p.TabID,
			WorkspaceID: p.WorkspaceID,
			Cwd:         paneDir(p),
			Agent:       "claude",
			AgentStatus: proto.StatusIdle,
		}
	}
	kind := host.ParsePane(a.PaneID).Kind
	if _, runtime := engineRuntimes[kind]; runtime || kind == host.Botmux {
		return none, errors.New(kind + " runs this agent itself")
	}
	h, ref, err := n.paneHost(a.PaneID)
	if err != nil {
		return none, err
	}
	launch, err := n.launcherFor(h.Kind())
	if err != nil {
		return none, err
	}
	if lh, ok := launch.(host.Host); !ok || lh.Kind() != h.Kind() {
		return none, errors.New(h.Kind() + " cannot start an agent in the agent's terminal")
	}
	return switchflow.NewSite(a, h, ref), nil
}

// switchNowElsewhere refuses a session.send with switch_now to session id that a runtime or a terminal-only agent
// takes (node.go), before it could take the message without the switch; nil for any other call.
func (n *Node) switchNowElsewhere(method, id string, params json.RawMessage) error {
	msg := modelswitch.SwitchNowElsewhereDecision(method, id, params)
	if msg == "" {
		return nil
	}
	return n.switching().Dropped(id, refusal(proto.CodeSwitchUnsupported, msg, nil))
}

// switchIdle is session.switch, inside the session's input turn (switchflow.Flow.Idle).
func (n *Node) switchIdle(ctx context.Context, id, launcher, from, model string) error {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return err
	}
	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	return n.switching().Idle(ctx, id, strings.TrimSpace(launcher), strings.TrimSpace(from), strings.TrimSpace(model))
}

// resumeTurn is the user's Resume of session id taking its turn (switchflow.Flow.Resume).
func (n *Node) resumeTurn(ctx context.Context, id string) (done func()) {
	if !validID(id) {
		return func() {} // nothing waits for or switches it: the start refuses it
	}
	return n.switching().Resume(ctx, id, n.starts.wait)
}
