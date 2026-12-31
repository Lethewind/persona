package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/telemetry"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Work agents (docs/integrations/launchers.md "Work agents"): pi, the Cursor CLI (cursor-agent) and the Antigravity
// CLI (agy). They are Agents the user works with, started in a herdr pane the way Claude and Codex are, with a model
// the start names (`--model`) and a first message. agy also takes an explicit `--effort` and its start's permission
// mode (agyModeFlags), Allow all when the start names none. The mode is fixed at the start: the apps cannot switch it
// in the pane (session.modes is refused), and ultracode is unsupported. The first message is never typed into the pane.
// pi's goes through its Persona extension (session.send); cursor-agent's and agy's go through herdr's agent.prompt,
// which only reaches an agent herdr detects.

const (
	cursorAgent             = "cursor"
	agyAgent                = "agy"
	workAgentPaneLockPrefix = "run-agent-in-pane:"
	// agyRemoteCLILauncher runs the interactive Antigravity CLI with `--remote-agent` in a herdr pane: the
	// conversations run in a hosted remote project (agy's own default; a wrapper or alias names another with --project).
	// It is not the ACP companion's `agy-remote` launcher (integrations/antigravity/lib/remote-agent.js), which stays
	// fail-closed until `agy acp` takes --remote-agent; the two never share a name, a process or a config directory.
	agyRemoteCLILauncher    = "agy-remote-cli"
	agyRemoteCLIDisplayName = "Antigravity CLI (remote)"
	agyRemoteAgentFlag      = "--remote-agent"
)

func isAgyRemoteCLIRow(l proto.Launcher) bool {
	return runtimeextras.IsAgyRemoteCLIRow(l, agyRemoteCLILauncher, agyAgent, agyRemoteCLIDisplayName)
}

// isAgyRemoteCLI: name runs as the built-in remote row. Never for a managed or external launcher of that name, nor
// when the listed row of that name is the user's own. Before the first listing (a herdr resume right after the node
// started) a pane line (discover) reads the list first, so a user's own launcher of that name keeps its words; when
// the list cannot be read, the name is the built-in row's, the only one Persona lists by default.
func (n *Node) isAgyRemoteCLI(name string, discover bool) bool {
	if name != agyRemoteCLILauncher || proto.IsExternalLauncher(name) {
		return false
	}
	if _, ok := n.managed.Launcher(name); ok {
		return false
	}
	list := mprobe.DefaultDiscovery.List()
	if list == nil {
		if !discover {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		read, err := n.launchers(ctx)
		if err != nil {
			return true
		}
		list = read
	}
	return slices.ContainsFunc(list, isAgyRemoteCLIRow)
}

// launcherRemoteAgent: the listed launcher name runs agy on remote agents (proto.Launcher.RemoteAgent). A launcher
// managed in Persona is listed by the hub, not this discovery, and is never one, whatever a row of its name says.
func (n *Node) launcherRemoteAgent(name string) bool {
	if _, ok := n.managed.Launcher(name); ok {
		return false
	}
	return slices.ContainsFunc(mprobe.DefaultDiscovery.List(), func(l proto.Launcher) bool { return l.Name == name && l.RemoteAgent })
}

// agyPaneLauncherQ is what an agy pane's start and herdr resume line begins with: `agy --remote-agent` for the
// built-in remote row, else the launcher's own command (launcherCommandQ). The row is no command of its own, so model
// lists and sign-in checks run plain agy for it (launcherCommandQ); agy 1.5.22 lists the same models either way.
func (n *Node) agyPaneLauncherQ(name string, q func(string) string) string {
	if n.isAgyRemoteCLI(name, true) {
		return agyAgent + " " + agyRemoteAgentFlag
	}
	return n.launcherCommandQ(name, q)
}

var agyRemoteProjectRe = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// workAgent is one such agent: its herdr name, and the program a start types when the launcher is the agent itself.
// The closed family rule lives in agentexec so the start path and the read-only resolver share one classification.
func workAgent(kind string) (herdrName, program string, ok bool) {
	w, ok := agentexec.WorkAgentForFamily(agentexec.Family(kind))
	return string(w.Herdr), w.Program, ok
}

func workAgentKind(launcher, agentType string) string {
	return runtimeextras.WorkAgentKind(launcher, agentType)
}

func workAgentFamily(kind string) agentexec.WorkAgent { return runtimeextras.WorkAgentFamily(kind) }

// workAgentPlanStartAllowed reports whether the family can start in --mode plan with this launcher and argv.
// Antigravity additionally refuses launchers carrying conflicting permission flags; Cursor always maps plan.
func (n *Node) workAgentPlanStartAllowed(ctx context.Context, kind, launcher string, argv []string) bool {
	if !workAgentFamily(kind).PlanMode {
		return false
	}
	if kind == agyAgent {
		return n.agyPlanStartAllowed(ctx, launcher, argv)
	}
	return true
}

// workAgentCommand is what a start types into the pane: the launcher (the program, for the agent's own name) with the
// model when one was picked, and for agy the effort when picked and the flags of its permission mode (agyModeFlags).
// The first message is delivered once the agent is up.
// pi also gets --approve: in a directory with project-local resources (.agents/, AGENTS.md, .pi/) it otherwise stops at
// its Trust prompt, which nobody at the pane answers, and the start is abandoned (#9462). The flag trusts the directory
// the start chose for this run only; it writes nothing to ~/.pi/agent/trust.json, so a pi the user runs keeps asking.
func workAgentCommand(launcher, program, model, effort, mode string) string {
	return workAgentCommandWithSettings(launcher, program, model, effort, mode, "")
}

func workAgentCommandWithSettings(launcher, program, model, effort, mode, settingsJSON string) string {
	// The command/mode rules are the shared pure agentexec policy; the node
	// injects its login-shell-aware quoting.
	return agentexec.WorkAgentCommand(launcher, program, model, effort, mode, settingsJSON, localShellQuote)
}

// A suffixed model is a concrete native variant. Select the sibling variant
// for an explicit effort so the two CLI options agree, including on restore.
func agyEffortModel(model, effort string) string {
	resolved, _ := proto.ResolveEffortVariantModel(model, effort)
	return resolved
}

func (n *Node) agyPaneStartModel(ctx context.Context, launcher, model, effort string) (string, error) {
	managedModel := ""
	if !shellLauncherNames()[launcher] {
		if managed, ok := n.managed.Launcher(launcher); ok {
			managedModel = managed.Model
		}
	}
	return panebind.ResolveAgyPaneStartModel(model, effort, managedModel, n.agyCatalogModels(launcher), func() ([]proto.AgentModel, error) {
		c, err := n.launcherModels(ctx, launcher, agyAgent, false)
		return c.Models, err
	})
}

// cursorPaneStartModel resolves a folded Cursor model row and optional effort into the concrete `--model` ID
// `cursor-agent` accepts, while passing direct concrete IDs through unchanged.
func (n *Node) cursorPaneStartModel(ctx context.Context, launcher, model, effort string) (string, error) {
	if model == "" {
		return "", nil
	}
	name := cmp.Or(launcher, cursorAgent)
	key := n.home + "\x00" + name + "\x00" + cursorAgent + "\x00" + n.catalogFingerprint(name)
	launcherModelsCache.Lock()
	cached, ok := launcherModelsCache.got[key]
	launcherModelsCache.Unlock()
	if !ok {
		c, err := n.launcherModels(ctx, name, cursorAgent, false)
		if err != nil {
			if effort == "" {
				return model, nil
			}
			return "", fmt.Errorf("verify Cursor model %q at effort %q: %w", model, effort, err)
		}
		cached = c
	}
	for _, m := range cached.Models {
		if m.ID != model || (len(m.EffortOptions) == 0 && len(m.EffortModels) == 0) {
			continue
		}
		want := cmp.Or(effort, m.DefaultEffort)
		if concrete := agentexec.CursorEffortModel(m, want); concrete != "" {
			return concrete, nil
		}
		if effort != "" {
			return "", fmt.Errorf("Cursor model %q does not offer effort %q", model, effort)
		}
		for _, level := range []string{"high", "medium", "xhigh", "max", "low", "minimal", "none"} {
			if concrete := agentexec.CursorEffortModel(m, level); concrete != "" {
				return concrete, nil
			}
		}
	}
	return model, nil
}

// cursorStartMode is the permission mode a Cursor start runs in: the one it names, else Allow all, as Persona starts
// Claude Code and agy.
func cursorStartMode(mode string) string { return cmp.Or(mode, proto.ModeBypass) }

// agyStartMode is the permission mode an agy start runs in: the one it names, else Allow all, as Persona starts Claude
// Code. A new terminal start with plan runs --mode plan unless EnforceReadonly is requested or the launcher conflicts.
func agyStartMode(mode string) string { return cmp.Or(mode, proto.ModeBypass) }

// agyAutoModeUnavailable reports whether this node's connected Antigravity runtime has advertised a restricted
// permission_modes set that omits "auto".
func (n *Node) agyAutoModeUnavailable(launcher string) bool {
	if n.runtimes == nil {
		return false
	}
	name := cmp.Or(launcher, agyAgent)
	h := n.runtimes.launcherRuntime(name)
	if h == nil && name != agyAgent {
		h = n.runtimes.launcherRuntime(agyAgent)
	}
	if h == nil {
		return false
	}
	l, ok := h.launcherNamed(name)
	if !ok && name != agyAgent {
		l, ok = h.launcherNamed(agyAgent)
	}
	return ok && l.PermissionModes != 0 && !slices.Contains(l.PermissionModes.List(), "auto")
}

// workAgentResume is how herdr resumes one Persona started: the same command with the session it was, when the agent
// has a session id Persona can hand back. Pi uses the session file reported by herdr's pi integration. Agy uses a
// verified native conversation ID when available. Cursor uses `--resume <uuid>` once linked to a native conversation
// (`cursor-cli-<uuid>` or `<uuid>`). Without a linked conversation, agy and Cursor start fresh.
func workAgentResume(kind, cmd, id string) string {
	if kind == piAgent && id != "" {
		return cmd + " --session " + dquote(id)
	}
	if kind == agyAgent && sessionassistant.UUIDPattern.MatchString(id) {
		return cmd + " --conversation " + id
	}
	if kind == cursorAgent {
		if native, ok := cursor.ECursorNativeID(id); ok {
			return cmd + " --resume " + native
		}
		if cursor.ECursorUUID.MatchString(id) {
			return cmd + " --resume " + strings.ToLower(id)
		}
	}
	return cmd
}

// startWorkAgent opens a tab in ws and runs the work agent there, then delivers the first message: to pi through the
// extension that lists the session (finishPiStart), to cursor-agent and agy through herdr's agent.prompt once herdr
// reports the agent, checked until the agent takes it (workAgentFirst). A pi whose extension never lists the session is
// quit; its tab stays at the shell, and typing the message into pi is refused.
func (n *Node) startWorkAgent(ctx context.Context, launch host.Launcher, cwd, launcher, kind, model, effort, mode, prompt, ws, tabName string) (*proto.Session, error) {
	return n.startWorkAgentWithResume(ctx, launch, cwd, launcher, kind, model, effort, mode, prompt, ws, tabName, "")
}

// startWorkAgentWithResume is startWorkAgent with an optional native Antigravity conversation UUID to resume
// (`agy --conversation <uuid>`), used when switching back to a parked Antigravity stretch (sessionexec/switchflow/move.go).
func (n *Node) startWorkAgentWithResume(ctx context.Context, launch host.Launcher, cwd, launcher, kind, model, effort, mode, prompt, ws, tabName, resumeConv string) (*proto.Session, error) {
	return n.startWorkAgentWithConfig(ctx, launch, cwd, launcher, kind, model, effort, mode, prompt, ws, tabName, resumeConv, nil)
}

func (n *Node) startWorkAgentWithConfig(ctx context.Context, launch host.Launcher, cwd, launcher, kind, model, effort, mode, prompt, ws, tabName, resumeConv string, orch *proto.OrchestratorConfig) (*proto.Session, error) {
	before := n.sessionsBefore(kind == piAgent && nodekit.VisitorFrom(ctx))
	herdrName, program, ok := workAgent(kind)
	if !ok {
		return nil, unsupportedAgentTypeError(kind)
	}
	if err := orch.Validate(); err != nil {
		return nil, refusal("invalid_orchestrator_model", err.Error(), nil)
	}
	start := n.workAgentStartOwner(kind)
	settings, err := start.prepare(ctx, launcher, model, effort, mode, orch)
	if err != nil {
		return nil, err
	}
	model, effort, mode, settingsJSON := settings.model, settings.effort, settings.mode, settings.settingsJSON
	autoDegraded := settings.autoDegraded
	created, err := n.newTab(ctx, launch, cwd, ws, tabName, "")
	if err != nil {
		return nil, err
	}
	pane := created.Pane.String()
	if adoptedPane(ctx) == nil {
		// Keep another start from taking this pane while its command or cleanup is still in flight. The adopted caller
		// holds the same lock (runAgentInPane); acquiring it again here would deadlock.
		unlock := n.execution().Writes().Take(workAgentPaneLockPrefix + pane)
		defer unlock()
		// The tab may have been claimed or adopted before the lock was acquired. Recheck instead of typing over its agent,
		// using only this pane's host: a successful answer from another host cannot prove this pane is empty.
		h := n.hosts.Get(host.ParsePane(pane).Kind)
		if h == nil {
			return nil, fmt.Errorf("host %s is unavailable", host.ParsePane(pane).Kind)
		}
		if err := n.refreshHosts(ctx, h); err != nil {
			return nil, err
		}
		if id := n.sessionOfPane(pane); id != "" {
			return nil, fmt.Errorf("pane %s already runs agent session %s", pane, id)
		}
	}
	if err := n.settleShell(ctx, pane); err != nil { // the fresh shell at rest first (shellsettle.go, #2570)
		return nil, err
	}
	start.beforeType(pane, cwd)
	shells := n.startPaneShells(ctx, launch, created)
	command := start.baseCommand(launcher)
	rawCmd := start.wrapVisitor(ctx, workAgentCommandWithSettings(command, program, model, effort, mode, settingsJSON), program)
	rawCmd = start.resumeCommand(pane, resumeConv, rawCmd)
	cmd := withHerdrAgent(typedHerdrAgent(launch, herdrName, shells...), rawCmd)
	cmd = start.commandEnv(ctx, cmd, shells...)
	cmd = n.workAgentStartCommand(ctx, launch, kind, command, cmd, shells...)
	if switchflow.CdFirst(ctx) {
		cmd = cdThen(cwd, cmd, shells...)
	}
	if mark := start.startingMark(pane); mark != nil {
		defer mark()
	}
	// The command goes through the start file, so a line break in it cannot meet a shell that runs each line on its
	// own (typedstart.go).
	typed, err := n.typeStartMode(ctx, launch, created, ws, "", cmd, false, shells...)
	if err != nil {
		if typed == nil {
			return nil, err
		}
		typed.done()
		return nil, n.abandonStart(ctx, created, kind, err)
	}
	done := typed.done
	defer done()
	if kind == piAgent {
		return n.finishPiStart(ctx, launch, created, cwd, launcher, model, prompt, done, before)
	}
	exited := &paneStartExit{file: typed.path}
	var welcome panebind.WelcomeWatch
	id, agent, err := n.waitWorkAgent(ctx, pane, herdrName, exited, &welcome)
	if err != nil {
		done()
		if rpcCode(err) == proto.CodeAgyStartTimeout {
			// The bound expired after the fresh tab's command was typed and no agent registered. This is a definitive
			// post-dispatch failure with no in-tab remedy (not a shell question or a stalled screen someone answers):
			// apply the default failed-start tab policy (startTabFailed) and close the fresh tab, releasing the backend
			// workspace launch receipt on confirmed close. Leaving it open would let a retry open a second agy tab
			// beside the abandoned one (#24107 review). The coded refusal with its reason and pane tail is returned
			// unchanged; a pane the user adopted is left untouched by the close policy.
			return nil, n.startTabFailed(ctx, launch, created, ws, "", err)
		}
		return nil, n.abandonStart(ctx, created, kind, err)
	}
	if err := start.afterRegistered(ctx, pane, exited, &welcome); err != nil {
		done()
		return nil, n.abandonStart(ctx, created, kind, err)
	}
	id = n.noteWorkAgent(ctx, launch, pane, id, cwd, launcher, kind, model, effort, mode, promptTitle(prompt))
	if autoDegraded {
		n.setAutoDegraded(id, true)
	}
	if prompt != "" {
		start.beforeFirstMessage(ctx, pane)
		// Typed once, then checked in the background until the agent is seen taking it (workagent_first.go, #11345).
		if err := n.workAgentFirst(ctx, pane, id, herdrName, prompt); err != nil {
			err = fmt.Errorf("send first message: %w", err)
			if adoptedPane(ctx) != nil && !errors.Is(err, host.ErrNotDelivered) && !errors.Is(err, host.ErrNoAgent) {
				// A switch's message (sessionexec/switchflow/move.go) may be in the agent: the session it is for goes with it.
				return &proto.Session{SessionID: id}, modelswitch.UnconfirmedStart(err)
			}
			return nil, err
		}
	}
	var session *proto.Session
	panes.WriteCurrent(id, n.resolveAlias, func(id string) { session = n.sessionFor(id, agent) }) // the look may be the scan that names it
	session.Agent = herdrName
	if autoDegraded {
		session.AutoDegraded = true
	}
	return session, nil
}

// A resident terminal server has its own environment. The plain CLI gets the
// companion's validated system default only in a private POSIX start script.
// Never copy node credentials into the pane, persist a proxy in a resume line,
// or replace a managed command, shell function or alias with a direct exec.
func (n *Node) workAgentStartCommand(ctx context.Context, launch host.Launcher, kind, command, cmd string, shells ...string) string {
	prepare := func(line string) string { return n.agentStartCommand(line, localShellQuote, shells...) }
	if kind != agyAgent || command != agyAgent || !n.typesStartFile(launch, shells...) || !takesAssign(shells...) {
		return prepare(cmd)
	}
	for _, sh := range shells {
		if strings.TrimPrefix(filepath.Base(sh), "-") == "fish" {
			return prepare(cmd)
		}
	}
	return netdiag.PaneProxyCommand(command, cmd, detectSystemProxy(ctx), prepare)
}

// finishPiStart waits for the extension in the pi just started to list its session, then sends the first message
// through it. The agent is quit and its tab is kept when the extension never lists it: the message is not typed into pi.
func (n *Node) finishPiStart(ctx context.Context, launch host.Launcher, created *host.Created, cwd, launcher, model, prompt string, done func(), before map[string]bool) (*proto.Session, error) {
	pane := created.Pane.String()
	id, err := light.WaitForExtension(ctx, piResumeWait, func() (string, bool) {
		id := n.runtimes.sessionInPane(pane, n.ownPane)
		return id, id != ""
	})
	if id == "" {
		if err == nil {
			screen, _ := n.readPane(ctx, pane, "recent-unwrapped", 30)
			err = refusal("pi_no_extension", fmt.Sprintf("pi 起来了，但 %d 秒内没有 Persona 扩展报这个会话，首条消息没有发送。装上扩展（pi install）再开。\n%s",
				int(piResumeWait.Seconds()), lastLines(screen, 12)), nil)
		}
		return nil, n.abandonStartAfterDone(ctx, created, piAgent, done, err)
	}
	if err := n.refreshHosts(ctx); err != nil {
		return nil, err
	}
	_, owner, live := n.runtimes.rowOf(id)
	if before != nil {
		if !live || owner.agent() != piAgent || owner.remoteAgent() || owner.isDaemon() {
			return nil, nodekit.ErrVisitorMismatch
		}
		if err := assistantguest.ClaimVisitor(n.state, id, before, recordwire.VisitorStart{}, runtimeIDRe.MatchString(id)); err != nil {
			return nil, err
		}
	}
	n.noteWorkAgent(ctx, launch, pane, id, cwd, launcher, piAgent, model, "", "")
	if prompt != "" {
		if !live {
			return nil, refusal("pi_no_extension", light.PiNoExtension+"。这次没有发送。", nil)
		}
		params, _ := json.Marshal(map[string]any{"session_id": id, "text": prompt})
		if _, err, _ := n.runtimeHandle(ctx, owner, "session.send", params); err != nil {
			return nil, fmt.Errorf("send first message: %w", err)
		}
	}
	a, _ := n.agent(id)
	if a.Agent == "" {
		a = host.Agent{Agent: piAgent, PaneID: pane}
	}
	session := n.sessionFor(id, a)
	session.Agent = piAgent
	return session, nil
}

// noteWorkAgent records the session as Persona's, bound to its pane, so herdr resumes it the way it was started. An agy's
// mode is its row's permission_mode (AppMode, modes.go currentModes): the mode its flags started it in.
func (n *Node) noteWorkAgent(ctx context.Context, launch host.Launcher, pane, id, cwd, launcher, kind, model, effort, mode string, startTitle ...string) string {
	title := ""
	if len(startTitle) > 0 {
		title = startTitle[0]
	}
	id = n.state.StartWorkAgent(id, n.resolveAlias, startPlaceOf(ctx, launch, pane, id), launcher, cwd, model, effort, mode, title, sourceproxy.SafeIfSet(sourceproxy.SourceFrom(ctx)))
	n.bindPaneSeen(pane, id, time.Now)
	n.namePersonaTab(ctx, pane, id) // the tab was marked before the session was known (personatab.go)
	return panes.WriteCurrent(id, n.resolveAlias, func(id string) {
		n.holdResume(ctx, launch, pane, id, agentLaunch{Agent: kind, Launcher: launcher, Model: model, Effort: effort, Mode: mode, ID: id})
	})
}

// workAgentRegisterWait bounds how long a start waits for herdr to report the work agent in its pane. A slow Windows
// cold start still registers within it; when the agy runtime package is missing or the companion never comes up, the
// wait must end as a failed start instead of polling forever: the hub deadline does not cancel the node handler for
// session.start, so an unbounded loop pinned the RPC, held the reload active slot and blocked node drain, and left the
// task dispatching with no failed start for task_retry (#24107). A variable so tests doctor.Shorten the bound.
var workAgentRegisterWait = 90 * time.Second

// waitWorkAgent waits until herdr reports an agent of herdrName in pane, and answers its session id (its own when it
// names one, else the pane's terminal row).
func (n *Node) waitWorkAgent(ctx context.Context, pane, herdrName string, exited *paneStartExit, welcome *panebind.WelcomeWatch) (string, host.Agent, error) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	registerDeadline := time.NewTimer(workAgentRegisterWait)
	defer registerDeadline.Stop()
	for {
		select {
		case <-ctx.Done():
			screen, _ := n.readPane(context.Background(), pane, "recent-unwrapped", 30)
			return "", host.Agent{}, fmt.Errorf("wait for %s: %w\n%s", herdrName, ctx.Err(), lastLines(screen, 12))
		case <-registerDeadline.C:
			screen, _ := n.readPane(context.Background(), pane, "recent-unwrapped", 30)
			detail := lastLines(screen, 12)
			if herdrName == agyAgent {
				// Post-dispatch registration timeout (#24107): the tab was opened and the start command typed, so this is
				// not the pre-dispatch agy_companion_offline refusal ("Nothing ran", node/starthost.go). The dedicated
				// agy_start_timeout code lets the hub word the failure accurately and render the bridge's deterministic
				// reason as last_error; the recent pane lines stay in the node message as the detail.
				reason := n.agyBridgeLastError()
				msg := i18n.T(i18n.Default, "rpc-errors."+proto.CodeAgyStartTimeout)
				if reason != "" {
					msg += "\n" + reason
				}
				if detail != "" {
					msg += "\n" + detail
				}
				data := map[string]any{}
				if reason != "" {
					data["last_error"] = reason
				}
				return "", host.Agent{}, refusal(proto.CodeAgyStartTimeout, msg, data)
			}
			return "", host.Agent{}, fmt.Errorf("wait for %s: timed out after %s waiting for the agent to register\n%s",
				herdrName, workAgentRegisterWait, detail)
		case <-ticker.C:
		}
		if herdrName == agyAgent {
			shown, _ := n.readPane(ctx, pane, "visible", 40)
			if err := panebind.CheckStartup(ctx, pane, shown, welcome, n.agyTrustPorts(exited)); err != nil {
				return "", host.Agent{}, err
			}
		}
		if err := n.refreshHosts(ctx); err != nil {
			continue
		}
		var found host.Agent
		var id string
		for candidate, a := range n.panes.View().Agents() {
			if a.PaneID == pane && a.Agent == herdrName {
				found, id = a, candidate
				break
			}
		}
		if id != "" {
			return id, found, nil
		}
	}
}

// abandonStartWait is how long each cleanup discovery window waits for herdr to report a slow-starting agent.
// It is a variable so tests can doctor.Shorten the no-agent path.
var abandonStartWait = time.Second

func (n *Node) abandonStartAfterDone(ctx context.Context, created *host.Created, kind string, done func(), err error) error {
	if done != nil {
		done()
	}
	return n.abandonStart(ctx, created, kind, err)
}

// abandonStart gives a slow-starting agent a bounded chance to appear and quits its reported session through quitAgent,
// keeping the terminal for the user. A user-picked pane is left untouched because pane and kind do not prove which
// start owns its foreground process. Discovery failure or ambiguity never sends keys. After each quit, fresh discovery
// runs again so a pi that moved from its pane-derived fallback ID to its real session ID is not mistaken for an exit.
func (n *Node) abandonStart(ctx context.Context, created *host.Created, kind string, err error) error {
	if created == nil || adoptedPane(ctx) != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	pane := created.Pane.String()
	for {
		id, ambiguous, discoverErr := n.waitForAbandonedWorkAgent(cctx, pane, kind)
		if discoverErr != nil {
			log.Printf("abandon start in pane %s: discover %s: %v", pane, kind, discoverErr)
			return err
		}
		if ambiguous {
			log.Printf("abandon start in pane %s: more than one %s agent is reported; leaving them for the user", pane, kind)
			return err
		}
		if id == "" {
			return err
		}
		h := n.hosts.Get(host.ParsePane(pane).Kind)
		if h == nil {
			return err
		}
		stopped, quitErr := n.quitAgentRound(cctx, id, pane, h, true, nil)
		if quitErr != nil {
			log.Printf("abandon start in pane %s: quit %s: %v", pane, kind, quitErr)
			return err
		}
		if !stopped {
			// The agent is still present. Only another fresh discovery may authorize another Ctrl+C pair.
			continue
		}
	}
}

// waitForAbandonedWorkAgent polls fresh host snapshots for one unambiguous work agent in pane. A stale in-memory row
// is never used as proof: only a successful refresh lets reportedWorkAgent inspect the committed live rows.
func (n *Node) waitForAbandonedWorkAgent(ctx context.Context, pane, kind string) (id string, ambiguous bool, refreshErr error) {
	hostKind := host.ParsePane(pane).Kind
	h := n.hosts.Get(hostKind)
	if h == nil {
		return "", false, fmt.Errorf("host %s is unavailable", hostKind)
	}
	deadline := time.Now().Add(abandonStartWait)
	for {
		if err := n.refreshHosts(ctx, h); err != nil {
			refreshErr = err
		} else {
			refreshErr = nil
			if id, ambiguous = n.reportedWorkAgent(pane, kind); id != "" || ambiguous {
				return id, ambiguous, nil
			}
		}
		if time.Now().After(deadline) {
			return "", false, refreshErr
		}
		select {
		case <-ctx.Done():
			return "", false, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// reportedWorkAgent returns the only matching live-row key. It first counts the raw rows from the latest answered
// host snapshot: duplicate Cursor/agy rows collapse into one live-row entry, so checking only the merged map would hide
// an unsafe ambiguity. A stale in-memory row alone is never used as proof.
func (n *Node) reportedWorkAgent(pane, kind string) (id string, ambiguous bool) {
	v := n.panes.View()
	raw := 0
	for a := range v.HostAgentsOf(host.ParsePane(pane).Kind) {
		if a.PaneID == pane && a.Agent == kind {
			raw++
		}
	}
	if raw > 1 {
		return "", true
	}
	if raw == 0 {
		return "", false
	}
	for candidate, a := range v.Agents() {
		if a.PaneID != pane || a.Agent != kind {
			continue
		}
		if id != "" {
			return "", true
		}
		id = candidate
	}
	return id, false
}

// paneMessage is the message content already decoded by the node's request dispatcher.
type paneMessage struct {
	Text        string
	Images      []proto.Image
	Source      *proto.MessageSource
	EchoSession string // a companion address routed to this pane
}

// workAgentCalls serves a hub call for a Cursor or agy session herdr runs. A message goes through herdr's agent.prompt
// (never typed blind), an interrupt is Esc through herdr. Agy reads the verified pane conversation when available,
// Cursor its linked one (cursor_pane.go). The pane's own calls (keys, screen, close) fall through to the node.
func (n *Node) workAgentCalls(ctx context.Context, method, id string, a host.Agent, params json.RawMessage, msg paneMessage) (any, error, bool) {
	if a.Agent == agyAgent {
		if res, err, handled := n.agyPaneCall(ctx, method, id, a.PaneID, params); handled {
			return res, err, true
		}
	}
	if a.Agent == cursorAgent { // its linked conversation's transcript (cursor_pane.go)
		if res, err, handled := n.cursorPaneCall(ctx, method, id, a, params); handled {
			return res, err, true
		}
	}
	switch method {
	case "session.items":
		notice := i18n.T(i18n.From(ctx), "node-cursor.pane_unread", i18n.Args{"agent": a.Agent})
		return map[string]any{"items": []proto.Item{{ID: a.Agent + "#0", Seq: 1, Role: "system", Kind: "notice", Text: notice,
			TS: time.Now().UTC()}}, "has_more": false, "history": a.Agent + "-pane:" + id, "to_seq": 1}, nil, true
	case "session.item", "session.image", "session.visualization":
		return nil, &rpc.Error{Code: codeNotFound, Message: "no item"}, true // 404, not a gateway failure (#13470)
	case "session.watch", "session.unwatch":
		return okResult(nil), nil, true
	case "session.send":
		var opts sendOpts
		_ = json.Unmarshal(params, &opts)
		if host.ParsePane(a.PaneID).Kind == host.Botmux { // it takes this as its owner's: the checks of the common send (node.go) first
			guest, room, _, _, _ := n.guests(nil).Resolve(id, "")
			if err := nodekit.OwnerSendOnly(params, n.sessionFlags().Visitor(id), guest, room, assistantguest.ErrAgent, assistantguest.ErrRoomRecord); err != nil {
				return nil, err, true
			}
		}
		owner, hasOwner := n.workAgentPaneOwner(a)
		if !hasOwner {
			return nil, nil, false
		}
		var timing telemetry.NodeSendTiming
		var sendErr error
		ctx, timing = runtimeextras.BeginNodeSend(ctx, n.logf, opts.ClientMsgID, "terminal")
		defer func() { timing.End(sendErr) }()
		// The common delivery receipt types the same message number once and replays its queued flag on a retry.
		queued, err := n.execution().Deliveries().OnceQueuedFlag(opts.ClientMsgID, func() (bool, error) {
			// A message typed meanwhile could meet the first one typed again (workAgentFirst).
			unlock := n.execution().Writes().Take(id)
			defer unlock()
			timing.Mark("typing_locked", true)
			if err := opts.checkTerminalCompact(ctx); err != nil {
				sendErr = err
				return false, err
			}
			if sw, isSwitcher := owner.(workAgentSwitchOwner); isSwitcher && opts.ApplySwitch {
				handled, err := sw.ApplySwitch(ctx, id, opts, msg)
				if handled {
					sendErr = err
					timing.Handed(err)
					return false, err
				}
			}
			answer, err := owner.Send(ctx, agentexec.SessionBinding(id), agentexec.SendRequest{
				Delivery: agentexec.Delivery{
					ClientMsgID: wireids.ClientMsgID(opts.ClientMsgID),
					Text:        msg.Text,
					Images:      msg.Images,
				},
				OnceID:      opts.OnceID,
				Steer:       opts.Steer,
				EchoSession: wireids.SessionID(msg.EchoSession),
				Source:      msg.Source,
			})
			if err != nil {
				sendErr = err
				return false, err
			}
			timing.Handed(nil)
			n.finishWorkAgentSend(id, a.PaneID, opts, answer.Queued())
			return answer.Queued(), nil
		})
		if err != nil {
			return nil, err, true
		}
		res := map[string]any{"ok": true}
		if queued {
			res["queued"] = true
		}
		return res, nil, true
	case "session.interrupt":
		owner, ok := n.workAgentPaneOwner(a)
		if !ok {
			return nil, nil, false
		}
		_, err := owner.Interrupt(ctx, agentexec.SessionBinding(id), agentexec.InterruptRequest{})
		return okResult(err), err, true
	case "session.modes":
		owner, ok := n.workAgentPaneOwner(a)
		if !ok {
			return nil, nil, false
		}
		if modes, ok := owner.(workAgentModesOwner); ok {
			res, err := modes.Modes(ctx, id, a, params)
			return res, err, true
		}
		// Cursor's mode, model and effort are fixed at start; left to the Claude Code path, shift+tab would be
		// pressed at a TUI that is not Claude Code's and fail as a 502. A launcher switch is taken before (node.go).
		return nil, refusal(proto.CodeModesUnsupported, i18n.T(i18n.Default, "rpc-errors.modes_unsupported"), nil), true
	default:
		return nil, nil, false
	}
}

// workAgentPaneOwner is the owner of one work-agent session running in a herdr pane. The dispatch recognizes the
// family once and calls the owner's operation; family-specific rules live on the owner.
type workAgentPaneOwner interface {
	agentexec.Sender
	agentexec.Interrupter
}

// workAgentSwitchOwner carries a pending launcher/engine switch with the next message before typing it.
type workAgentSwitchOwner interface {
	ApplySwitch(ctx context.Context, id string, opts sendOpts, msg paneMessage) (handled bool, err error)
}

// workAgentModesOwner handles session.modes for the pane family; a family without it keeps the unsupported refusal.
type workAgentModesOwner interface {
	Modes(ctx context.Context, id string, a host.Agent, params json.RawMessage) (any, error)
}

func (n *Node) workAgentPaneOwner(a host.Agent) (workAgentPaneOwner, bool) {
	switch a.Agent {
	case agyAgent:
		return agyPaneOwner{n: n, agent: a}, true
	case cursorAgent:
		return cursorPaneOwner{n: n, agent: a}, true
	default:
		return nil, false
	}
}

// agyPaneOwner executes the send/interrupt/mode operations of an Agy (Antigravity) session in a herdr pane. Its
// delivery confirmation, TUI queue recognition, echo correlation and engine switch stay here with the Agy transcript.
type agyPaneOwner struct {
	n     *Node
	agent host.Agent
}

func (o agyPaneOwner) Send(ctx context.Context, b agentexec.Binding, req agentexec.SendRequest) (agentexec.SendAnswer, error) {
	n, a := o.n, o.agent
	id := string(b.SessionID)
	rawText := req.Text
	var queued bool
	send := func() error {
		text, err := n.attachWorkAgentImages(rawText, req.Images)
		if err != nil {
			return err
		}
		if req.Steer {
			if err := n.steerPane(ctx, id, a.PaneID, agyAgent); err != nil {
				return err
			}
		}
		typedAt := time.Now()
		delivery := n.watchAgySend(id, a.PaneID, text, typedAt)
		beforeQueued := -1
		beforeScreen := ""
		if a.AgentStatus == proto.StatusWorking || a.AgentStatus == proto.StatusBlocked || n.workSent.recent(a.PaneID, typedAt) {
			if screen, err := n.readPane(ctx, a.PaneID, "visible", 80); err == nil {
				beforeScreen = screen
				beforeQueued = len(nodekit.ParseAgyQueuedLines(screen))
			}
		}
		if req.EchoSession != "" && string(req.EchoSession) != agyAgent+"-"+n.agyConversation(id, a.PaneID) {
			return refusal(proto.CodeStaleRoute, i18n.T(i18n.From(ctx), "rpc-errors.agent_stopped"), map[string]any{"delivered": "none"})
		}
		if err := n.promptWorkAgent(ctx, id, a.PaneID, text, beforeScreen); err != nil {
			return err
		}
		telemetry.NodeSendOf(ctx).Wrote(true)
		queued, err = n.confirmAgySend(ctx, id, a.PaneID, text, typedAt, delivery, beforeQueued)
		telemetry.NodeSendOf(ctx).Confirmed(err == nil, err)
		return err
	}
	clientMsgID := string(req.ClientMsgID)
	if clientMsgID != "" && !nodeassistant.IsSyntheticSegmentMsgID(clientMsgID) {
		after := n.agyEchoBase(id, a.PaneID)
		if err := n.sendWithEcho(cmp.Or(string(req.EchoSession), id), clientMsgID, rawText, len(req.Images), after, req.Source, nil, send); err != nil {
			return agentexec.SendAnswer{}, err
		}
	} else if err := send(); err != nil {
		return agentexec.SendAnswer{}, err
	}
	outcome := agentexec.SendDelivered
	if queued {
		outcome = agentexec.SendQueued
	}
	return agentexec.SendAnswer{Outcome: outcome}, nil
}

func (o agyPaneOwner) Interrupt(ctx context.Context, _ agentexec.Binding, _ agentexec.InterruptRequest) (agentexec.InterruptOutcome, error) {
	return o.n.interruptWorkAgent(ctx, o.agent.PaneID)
}

func (o agyPaneOwner) ApplySwitch(ctx context.Context, id string, opts sendOpts, msg paneMessage) (bool, error) {
	_ = o.n.state.Loaded(ctx)
	ps := o.n.switching().Pending(id)
	if ps == nil || ps.Agent == "" {
		return false, nil
	}
	return o.n.switchingFor(opts).Move(ctx, id, o.agent.PaneID, agyAgent, *ps, msg.Text, len(msg.Images) > 0)
}

func (o agyPaneOwner) Modes(ctx context.Context, id string, a host.Agent, params json.RawMessage) (any, error) {
	err := o.n.agyPaneModesCall(ctx, id, a, params)
	return okResult(err), err
}

// cursorPaneOwner executes the send/interrupt operations of a Cursor CLI session in a herdr pane. Its conversation
// transcript is its linked one (cursor_pane.go); a prompt is sent straight through herdr's agent.prompt.
type cursorPaneOwner struct {
	n     *Node
	agent host.Agent
}

func (o cursorPaneOwner) Send(ctx context.Context, b agentexec.Binding, req agentexec.SendRequest) (agentexec.SendAnswer, error) {
	n, a := o.n, o.agent
	id := string(b.SessionID)
	text, err := n.attachWorkAgentImages(req.Text, req.Images)
	if err != nil {
		return agentexec.SendAnswer{}, err
	}
	if req.Steer {
		if err := n.steerPane(ctx, id, a.PaneID, cursorAgent); err != nil {
			return agentexec.SendAnswer{}, err
		}
	}
	if err := n.promptWorkAgent(ctx, id, a.PaneID, text, ""); err != nil {
		return agentexec.SendAnswer{}, err
	}
	return agentexec.SendAnswer{Outcome: agentexec.SendDelivered}, nil
}

func (o cursorPaneOwner) Interrupt(ctx context.Context, _ agentexec.Binding, _ agentexec.InterruptRequest) (agentexec.InterruptOutcome, error) {
	return o.n.interruptWorkAgent(ctx, o.agent.PaneID)
}

// attachWorkAgentImages saves the request images and appends the shared <attached_images> block. The text is trimmed
// exactly as the work-agent prompt path always did; the number of images is the request's, including a failed save.
func (n *Node) attachWorkAgentImages(text string, images []proto.Image) (string, error) {
	if len(images) == 0 {
		return text, nil
	}
	paths, err := n.saveImages(images)
	if err != nil {
		return text, err
	}
	return strings.TrimSpace(n.attachSavedImages(text, paths, images)), nil
}

// promptWorkAgent sends one herdr agent.prompt and classifies a host refusal. beforeScreen is the screen read before
// the prompt when the family may recognize a dialog from it; empty keeps the generic classification.
func (n *Node) promptWorkAgent(ctx context.Context, id, pane, text, beforeScreen string) error {
	if err := n.hostPrompt(ctx, pane, text); err != nil {
		if r := deliveryRefusal(err); r != nil {
			if (errors.Is(err, host.ErrDialogOpen) || errors.Is(err, host.ErrAgentBlocked)) && beforeScreen != "" && screen.Choosing(beforeScreen) {
				r = dialogRefusalOf(beforeScreen, false)
			}
			log.Printf("send %s: the host refused it, nothing typed: %v", id, err)
			return r
		}
		return fmt.Errorf("send: %w", err)
	}
	return nil
}

// interruptWorkAgent presses the one Escape that stops a work-agent turn. Both families share the key and the reply.
func (n *Node) interruptWorkAgent(ctx context.Context, pane string) (agentexec.InterruptOutcome, error) {
	if err := n.sendKeys(ctx, pane, "escape"); err != nil {
		return 0, err
	}
	return agentexec.InterruptRequested, nil
}

// finishWorkAgentSend runs the bookkeeping that follows an accepted pane prompt for every family: clears a lost
// first-message marker, keeps the pane marked working so an immediate interrupt reaches the turn, and notifies the
// session list. A queued answer also notifies the autonomy/taint stream once.
func (n *Node) finishWorkAgentSend(id, pane string, opts sendOpts, queued bool) {
	n.lostFirst.clear(id) // the message the start could not deliver went in now, or another one
	// Working until herdr shows the turn, so an interrupt right after the send stops it (worksent.go, #11437).
	n.workSent.mark(pane, time.Now())
	n.notifySessionsSoon()
	time.AfterFunc(workSentGrace+100*time.Millisecond, func() { n.notifySessionsSoon() })
	if queued {
		runtimeextras.QueuedInput(id, runtimeextras.InputNamed(opts.ClientMsgID, opts.OnceID)).Send(n.peer) // autonomy/taint
	}
}

// workAgentStartSettings are the resolved command and start-time facts one family needs before the tab is opened.
type workAgentStartSettings struct {
	model, effort, mode, settingsJSON string
	autoDegraded                      bool
}

// workAgentStartOwner owns the family-specific differences of starting a work agent in a fresh herdr pane. The common
// start flow (open tab, settle shell, type the command, wait for registration, record the session, first message) is
// shared once; only the differences named below live on an owner.
type workAgentStartOwner interface {
	prepare(ctx context.Context, launcher, model, effort, mode string, orch *proto.OrchestratorConfig) (workAgentStartSettings, error)
	beforeType(pane, cwd string)
	baseCommand(launcher string) string
	wrapVisitor(ctx context.Context, rawCmd, program string) string
	resumeCommand(pane, resumeConv, rawCmd string) string
	commandEnv(ctx context.Context, cmd string, shells ...string) string
	startingMark(pane string) func()
	afterRegistered(ctx context.Context, pane string, exited *paneStartExit, welcome *panebind.WelcomeWatch) error
	beforeFirstMessage(ctx context.Context, pane string)
}

func (n *Node) workAgentStartOwner(kind string) workAgentStartOwner {
	switch kind {
	case agyAgent:
		return agyWorkAgentStartOwner{n: n}
	case cursorAgent:
		return cursorWorkAgentStartOwner{n: n}
	default:
		return piWorkAgentStartOwner{n: n}
	}
}

// defaultWorkAgentStartOwner supplies the common no-op/identity steps every family shares; owners embed it and
// override only the steps their CLI actually has.
type defaultWorkAgentStartOwner struct{}

func (defaultWorkAgentStartOwner) beforeType(string, string) {}
func (defaultWorkAgentStartOwner) baseCommand(launcher string) string {
	return launcher
}
func (defaultWorkAgentStartOwner) wrapVisitor(_ context.Context, rawCmd, _ string) string {
	return rawCmd
}
func (defaultWorkAgentStartOwner) resumeCommand(_, _, rawCmd string) string { return rawCmd }
func (defaultWorkAgentStartOwner) commandEnv(_ context.Context, cmd string, _ ...string) string {
	return cmd
}
func (defaultWorkAgentStartOwner) startingMark(string) func() { return nil }
func (defaultWorkAgentStartOwner) afterRegistered(context.Context, string, *paneStartExit, *panebind.WelcomeWatch) error {
	return nil
}
func (defaultWorkAgentStartOwner) beforeFirstMessage(context.Context, string) {}

// piWorkAgentStartOwner is the generic typed-CLI start: no model/effort/mode flags, no hooks and no pane-specific
// readiness or trust step. A visitor start is wrapped for the terminal isolation profile.
type piWorkAgentStartOwner struct {
	defaultWorkAgentStartOwner
	n *Node
}

func (o piWorkAgentStartOwner) prepare(_ context.Context, _, model, effort, mode string, orch *proto.OrchestratorConfig) (workAgentStartSettings, error) {
	if !orch.Empty() {
		return workAgentStartSettings{}, fmt.Errorf("orchestrator settings are only supported for Antigravity starts")
	}
	return workAgentStartSettings{model: model}, nil
}
func (o piWorkAgentStartOwner) wrapVisitor(ctx context.Context, rawCmd, program string) string {
	if nodekit.VisitorFrom(ctx) {
		return nodekit.VisitorTyped(o.n.bin, nodekit.VisitorTerminal, rawCmd, program, localShellQuote)
	}
	return rawCmd
}

// cursorWorkAgentStartOwner resolves the folded Cursor model and its default permission mode, installs the cursor
// launch hooks, records the launch before the command and waits for its input box before the first message.
type cursorWorkAgentStartOwner struct {
	defaultWorkAgentStartOwner
	n *Node
}

func (o cursorWorkAgentStartOwner) prepare(ctx context.Context, launcher, model, effort, mode string, orch *proto.OrchestratorConfig) (workAgentStartSettings, error) {
	if !orch.Empty() {
		return workAgentStartSettings{}, fmt.Errorf("orchestrator settings are only supported for Antigravity starts")
	}
	resolved, err := o.n.cursorPaneStartModel(ctx, launcher, model, effort)
	if err != nil {
		return workAgentStartSettings{}, err
	}
	mode = cmp.Or(mode, o.n.cursorDefaultPermissionMode())
	o.n.ensureCursorHooksForLaunch() // cursorhooks.go: the pane reports its conversation from the first event
	// The concrete model names the effort, so none is recorded beside it.
	return workAgentStartSettings{model: resolved, mode: mode}, nil
}
func (o cursorWorkAgentStartOwner) beforeType(pane, cwd string) {
	o.n.noteCursorLaunch(pane, cwd, time.Now()) // before the command: only what this Cursor reports counts (cursor_pane.go)
}
func (o cursorWorkAgentStartOwner) beforeFirstMessage(ctx context.Context, pane string) {
	o.n.waitCursorReady(ctx, pane) // its input box first (workagent_first.go)
}

// agyWorkAgentStartOwner owns Antigravity's model/effort/mode and orchestrator settings, its launcher quoting and
// conversation resume, the MCP ownership mark, proxy environment and folder trust.
type agyWorkAgentStartOwner struct {
	defaultWorkAgentStartOwner
	n *Node
}

func (o agyWorkAgentStartOwner) prepare(ctx context.Context, launcher, model, effort, mode string, orch *proto.OrchestratorConfig) (workAgentStartSettings, error) {
	resolved, err := o.n.agyPaneStartModel(ctx, launcher, model, effort)
	if err != nil {
		return workAgentStartSettings{}, err
	}
	settingsJSON := ""
	if orchNorm := orch.Normalized(); orchNorm != nil {
		if resolved != "" && !proto.IsOrchestratorModelID(resolved) {
			return workAgentStartSettings{}, refusal("orchestrator_requires_orchestrator_model", "Orchestrator planner and executor settings require an Orchestrator model", nil)
		}
		var catalogModels []proto.AgentModel
		if c, err := o.n.launcherModels(ctx, launcher, agyAgent, false); err == nil {
			catalogModels = c.Models
		} else if c, ok := o.n.agyRuntimeModels(); ok {
			catalogModels = c.Models
		}
		_, _, provider, _ := o.n.agyManagedChannel(ctx, launcher)
		settingsJSON = agyLaunchSettingsJSON(provider, orchNorm, catalogModels)
	}
	mode = agyStartMode(mode)
	autoDegraded := false
	if mode == "auto" && o.n.agyAutoModeUnavailable(launcher) {
		mode = proto.ModeBypass
		autoDegraded = true
	}
	o.n.ensureAgyHooksForLaunch() // agyhooks.go (#13950): ensure hooks exist before agy starts
	return workAgentStartSettings{model: resolved, effort: effort, mode: mode, settingsJSON: settingsJSON, autoDegraded: autoDegraded}, nil
}
func (o agyWorkAgentStartOwner) baseCommand(launcher string) string {
	return o.n.agyPaneLauncherQ(launcher, localShellQuote)
}
func (o agyWorkAgentStartOwner) resumeCommand(pane, resumeConv, rawCmd string) string {
	if !sessionassistant.UUIDPattern.MatchString(resumeConv) {
		return rawCmd
	}
	o.n.panes.UnclearAgy(pane, resumeConv)
	return workAgentResume(agyAgent, rawCmd, resumeConv)
}
func (o agyWorkAgentStartOwner) commandEnv(ctx context.Context, cmd string, shells ...string) string {
	if src := sourceproxy.SafeIfSet(sourceproxy.SourceFrom(ctx)); src.Role != "" && os.Getenv(modelhttp.SourceHostsEnv) != "" {
		if raw, err := json.Marshal(src); err == nil {
			return sourceproxy.PaneCommandEnv(cmd, string(raw), localShellQuote, localEnvironment, shells...)
		}
	}
	return cmd
}
func (o agyWorkAgentStartOwner) startingMark(pane string) func() {
	// Mark this pane before typing agy so its immediate MCP initialize/tools/list sees Persona ownership (#36744).
	return o.n.agyStarting.Begin(pane)
}
func (o agyWorkAgentStartOwner) afterRegistered(ctx context.Context, pane string, exited *paneStartExit, welcome *panebind.WelcomeWatch) error {
	// In a folder agy has not trusted (a new worktree), its trust dialog holds the input box (agytrust.go, #11424).
	return o.n.agyTrustFolder(ctx, pane, exited, welcome)
}
