package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/node/localext"
	"log"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
)

type a2aIdleKey struct{}

type a2aPriorityKey struct{}

type a2aPriorityOpts struct {
	Priority  string
	Interrupt bool
}

func (o a2aPriorityOpts) urgent() bool {
	return o.Priority == "urgent" || o.Priority == "p0"
}

func withA2APriority(ctx context.Context, o a2aPriorityOpts) context.Context {
	return context.WithValue(ctx, a2aPriorityKey{}, o)
}

func a2aPriorityFrom(ctx context.Context) a2aPriorityOpts {
	o, _ := ctx.Value(a2aPriorityKey{}).(a2aPriorityOpts)
	return o
}

func a2aBusy() error {
	return refusal("a2a_session_busy", "A2A delivery is waiting for a live, idle session", nil)
}

func a2aTurnInterrupted() error {
	return refusal("a2a_turn_interrupted", "interrupted active non-urgent turn for urgent A2A delivery", map[string]any{
		"delivered": "none",
		"retryable": true,
	})
}

func (n *Node) a2aSessionReady(ctx context.Context, id string, wake, refresh bool) error {
	return n.a2aSessionReadyFor(ctx, id, wake, refresh, a2aPriorityOpts{})
}

func (n *Node) a2aSessionReadyFor(ctx context.Context, id string, wake, refresh bool, opt a2aPriorityOpts) error {
	for _, sess := range n.sessionList(ctx, refresh) {
		if sess.SessionID != id || sess.Archived || sess.Starting {
			continue
		}
		if sess.QueuedRelayed == 0 && len(proto.WaitingQueued(sess)) == 0 && (sess.Status == proto.StatusIdle || sess.Status == proto.StatusDone) {
			return nil
		}
		if sess.Status == proto.StatusWorking {
			// Opt-in urgent priority on a busy headless Claude assistant conversation may front-queue
			// ahead of normal queued inputs (and optionally interject/send_now) without losing them.
			if opt.urgent() && n.isLiveHeadlessClaudeAssistant(id) {
				return nil
			}
			// Opt-in urgent interrupt on a busy Antigravity runtime assistant cleanly reuses native
			// runtime Interject preemption (steer: true + wrapped interject context, #22534).
			if opt.Interrupt && n.runtimeAssistant(id) {
				if h, _, ok := n.runtimes.belongs(id); ok && h != nil && h.traits().companionSteer {
					return nil
				}
			}
			// Other busy sessions (Codex, generic runtime, terminal) receive one non-StopUser turn
			// interrupt and ask the manager to retry delivery once the session settles.
			if opt.Interrupt {
				if err := n.a2aInterruptBusy(ctx, id, sess.Agent); err != nil {
					return a2aBusy()
				}
				return a2aTurnInterrupted()
			}
			return a2aBusy()
		}
		if sess.QueuedRelayed != 0 || len(proto.WaitingQueued(sess)) != 0 {
			if opt.urgent() && n.isLiveHeadlessClaudeAssistant(id) {
				return nil
			}
			return a2aBusy()
		}
		if !wake || sess.Status != proto.StatusOffline {
			return a2aBusy()
		}
		caps := sess.Capabilities
		if n.isAssistantSession(id) {
			if caps != nil && !caps.Send {
				return a2aBusy()
			}
			cause := n.stopCause(id)
			if caps != nil && caps.StopCause != "" {
				cause = caps.StopCause
			}
			if cause != "" && cause != proto.StopIdle && cause != proto.StopRestart {
				return n.stoppedRefusal(id)
			}
			return nil
		}
		if sess.SourceKind == proto.SourceRuntime && caps != nil &&
			caps.Send && caps.A2AWakeOnSend && (caps.StopCause == "" || caps.StopCause == proto.StopIdle || caps.StopCause == proto.StopRestart) {
			return nil
		}
		return a2aBusy()
	}
	return a2aBusy()
}

func (n *Node) isLiveHeadlessClaudeAssistant(id string) bool {
	status := n.Assistants().Status(id)
	return status.Alive && status.Agent == "claude"
}

// a2aInterruptBusy interrupts an active non-urgent turn without recording StopUser so the
// session stays eligible for immediate urgent A2A delivery once it settles.
func (n *Node) a2aInterruptBusy(ctx context.Context, id, kind string) error {
	if h, _, ok := n.runtimes.belongs(id); ok && h != nil {
		return n.assistantInterruptRuntime(ctx, id, "a2a_urgent", "urgent_delivery")
	}
	if n.codexJoined(id) || n.externalCodex(id) {
		return n.interruptCodex(ctx, id)
	}
	if n.isAssistantSession(id) {
		return n.interruptAssistantTarget(id)
	}
	if !n.cli(kind).steerGate(id) {
		return a2aBusy()
	}
	if _, live := n.agent(id); !live {
		if handled, err := n.interruptOutside(ctx, id); handled {
			return err
		}
	}
	n.logf("session %s: sending Esc source=a2a at_ms=%d", id, time.Now().UnixMilli())
	return n.keys(ctx, id, []string{"esc"}, "")
}

func (n *Node) a2aIdleSession(ctx context.Context, id string, wake, refresh bool) bool {
	return n.a2aSessionReady(ctx, id, wake, refresh) == nil
}

func (n *Node) a2aSendReady(ctx context.Context, id string) error {
	if wake, a2a := ctx.Value(a2aIdleKey{}).(bool); a2a {
		return n.a2aSessionReadyFor(ctx, id, wake, false, a2aPriorityFrom(ctx))
	}
	return nil
}

// paneFor returns the pane hosting a live session, refreshing herdr state once if needed.
func (n *Node) paneFor(ctx context.Context, id string) (string, error) {
	if route, ok := sessionRouteFrom(ctx); ok && route.Kind == proto.SessionRouteTerminal {
		return n.paneForRoute(id, route)
	}
	if a, ok := n.agent(id); ok {
		return a.PaneID, nil
	}
	if err := n.refreshHosts(ctx); err == nil { // the whole snapshot: agents the host does not detect (a compatible CLI) too
		if a, ok := n.agent(id); ok {
			return a.PaneID, nil
		}
	}
	// A claude Persona drives still has the session open (its process names an enabled engine's pane) even when the
	// live list lost the row: a socket blip, or a process read that missed. Type there. Do not resume.
	if pane, ok := n.drivenClaudePane(id); ok {
		log.Printf("session %s: not on the live list; its claude is in %s", id, pane)
		return pane, nil
	}
	// A botmux session parked for too long to be listed is still botmux's: a reply goes to botmux, which resumes it,
	// not to a claude --resume of ours.
	if h := n.botmuxHost(); h != nil {
		if a, err := h.Agent(ctx, host.PaneRef{Kind: host.Botmux, ID: id}); err == nil && a != nil {
			return a.PaneID, nil
		}
	}
	// A claude the user started in tmux has no host agent: its own record names the pane (#2562).
	if pane := n.outsidePaneOf(id); pane != "" {
		return pane, nil
	}
	return "", fmt.Errorf("session %s is not running", id)
}

func (n *Node) send(ctx context.Context, id, text string, images []proto.Image, opts sendOpts) error {
	// A new turn must not start while the previous turn's checkpoint is still reading the working tree: otherwise
	// edits made by this turn would be attributed to the previous one (#12533).
	if err := n.checkpoints.Wait(ctx, id); err != nil {
		return err
	}
	telemetry.NodeSendOf(ctx).Mark("checkpoint_waited", true)
	if sessionexec.IsExitCommand(text) {
		release := n.execution().Recovery().Take(id)
		defer release()
	}
	// Two sends at once (quick taps, two phones) would both find the box empty and type into each other, or the second
	// would see the first still in the box and be refused as a draft: one at a time, in the order they came.
	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	telemetry.NodeSendOf(ctx).Mark("typing_locked", true)
	return n.namedSendRefusal(ctx, id, n.sendLocked(ctx, id, text, images, opts))
}

// sendLocked sends to the agent with its input lock held.
func (n *Node) sendLocked(ctx context.Context, id, text string, images []proto.Image, opts sendOpts) error {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return err
	}
	if isGuest, isRoom, _, _, _ := n.guests(nil).Resolve(id, ""); isGuest {
		if isRoom {
			return assistantguest.ErrRoomRecord
		}
		return assistantguest.ErrAgent
	}
	if err := n.a2aSendReady(ctx, id); err != nil {
		return err
	}
	if opts.WaitForEffort {
		if err := n.terminalEdits().EffortBarrier(ctx, id); err != nil {
			return err
		}
	}
	if opts.SwitchNow {
		// The assistant's agent_switch (#5973): the switch it picked goes with this message now, or nothing does
		// (switchflow.Flow.ReadyNow). Anything but a running Claude Code agent with that switch waiting is
		// refused here, before a path below could type the message on the launcher the agent runs on.
		if _, err := n.switching().ReadyNow(ctx, id); err != nil {
			return err
		}
		opts.ApplySwitch = true
	}
	msg := agentexec.Delivery{Text: text, Images: images}
	if route, ok := sessionRouteFrom(ctx); ok && route.Kind == proto.SessionRouteAppServer {
		return n.sendToCodexApp(ctx, id, msg, opts.Steer)
	}
	if handled, err := n.sendCreatedCodexApp(ctx, id, text, images, opts.Steer); handled {
		return telemetry.NodeSendOf(ctx).Via("codex_app").Handed(err)
	}
	if route, ok := sessionRouteFrom(ctx); !ok || route.Kind != proto.SessionRouteTerminal {
		if n.externalCodex(id) {
			if n.codexResumableIn(ctx, id, nil) { // nothing runs it: a stopped agent takes no messages (stopped.go, #4754)
				return n.stoppedRefusal(id)
			}
			return n.sendToCodexApp(ctx, id, msg, opts.Steer)
		}
	}
	selected, err := n.sessionSelectedSkills(ctx, id, text)
	if err != nil {
		return err
	}
	if r := n.agentsListRefusal(id); r != nil { // claudebg.go
		return r
	}
	if _, live := n.agent(id); !live {
		// A claude in a pane Persona drives is typed into that pane below, not handed to an outside inbox and not
		// resumed. One outside Persona's panes (the desktop app, another terminal) uses its peer inbox, or a
		// refusal saying why not; never a second claude on the same transcript (claudebg.go).
		if _, driven := n.drivenClaudePane(id); !driven {
			if opts.Steer {
				if err := n.steerOutside(ctx, id); err != nil {
					return err
				}
			}
			if handled, err := n.sendOutside(ctx, id, text, images); handled {
				return telemetry.NodeSendOf(ctx).Via("outside").Handed(err)
			}
		}
	}
	n.listPolicy.Suggestions().Drop(id)
	if sessionexec.IsExitCommand(text) && len(images) == 0 && !n.isAssistantSession(id) && !n.runtimeAssistant(id) {
		return n.exitAgent(ctx, id)
	}
	pane, err := n.paneFor(ctx, id)
	if err != nil {
		ctx = n.withResumeHost(ctx, id)
	}
	if rpcCode(err) == codeRouteUnavailable {
		return err // the leased pane is not this session's: no resume, no new terminal
	}
	if err != nil && (n.codexPath(id) != "" || n.traexPath(id) != "") {
		return n.stoppedRefusal(id) // a stopped Codex or TRAE CLI takes no messages (stopped.go, #4754)
	}
	m := paneSend{n: n, id: id, msg: msg, opts: opts}
	if len(selected) > 0 {
		m.skills = localext.Instructions(selected)
	}
	if err != nil {
		if opts.SwitchNow { // gone since ReadyNow: nothing below would carry the switch out
			return n.switching().Dropped(id, refusal(proto.CodeSwitchUnsupported, fmt.Sprintf("session %s is not running in one of Persona's terminals: there is no agent to switch (%v)", id, err), nil))
		}
		// A transcript a session of the desktop app went on from: the message goes on in that session (#14394).
		if cur := n.desktopWentOn(ctx, id); cur != "" {
			return telemetry.NodeSendOf(ctx).Via("desktop_app").Handed(n.sendWentOn(ctx, id, cur, text, images, opts))
		}
		// A session of the desktop app's sidebar that nothing runs: the app opens it, and the message goes to its inbox,
		// not to a claude --resume of ours (claudedesktop_open.go).
		if handled, err := n.sendThroughDesktopApp(ctx, id, text, images); handled {
			return telemetry.NodeSendOf(ctx).Via("desktop_app").Handed(err)
		}
		ctx, err = n.forkTerminal(ctx, id)
		if err != nil {
			return err
		}
		// A session continuing in a runtime is taken over there (runtimecontrol.go).
		if _, ok := engineRuntimes[n.startKind(ctx)]; ok {
			return telemetry.NodeSendOf(ctx).Via("runtime").Handed(n.continueInRuntime(ctx, id, text, images, opts.ClientMsgID))
		}
		if r := n.notRunningRefusal(ctx, id); r != nil {
			return r
		}
		// A claude outside Persona's panes that has it open (Claude's desktop app, another terminal, a background run)
		// is no stopped agent: refused as open elsewhere, as before (openelsewhere.go).
		if r := n.openElsewhereRefusal(id); r != nil {
			return r
		}
		// A stopped agent takes no messages; its terminal page's Resume brings it back (stopped.go, #4754). Only a
		// branch nothing has started yet (fork.go) is started by its first message, with the launcher it came from.
		// Desktop-owned sessions return through sendThroughDesktopApp above, including an import or opening failure.
		if !n.freshFork(id) && !n.desktopSession(id) {
			return n.stoppedRefusal(id)
		}
		r := n.resumeWith(id, opts)
		fresh := n.freshFork(id)
		s, err := n.start(ctx, r.cwd, r.launcher, "", id, r.workspaceID, r.mode, r.effort, r.tab, "", "", r.execution)
		if err != nil {
			if fresh {
				return forkResumeFailed(ctx, id, err) // the branch's chat says why its first message did not go (#22976)
			}
			return err
		}
		n.forkStarted(id)
		// start returns early when Claude comes up blocked (a dialog of its own): the text would answer it.
		if err := n.checkPaneFor(ctx, s.PaneID, "claude", sendOpts{}); err != nil {
			return err
		}
		return claudeSend{m}.deliver(ctx, s.PaneID)
	}
	a, _ := n.agent(id)
	return n.paneOwner(m, a).send(ctx, pane)
}

// paneOwner is the agent a pane belongs to, for what the CLIs do differently there.
type paneOwner interface {
	// send puts the owner's message into pane.
	send(ctx context.Context, pane string) error
	// escStops says whether Esc in pane stops something now. a is the session's live row, if live.
	escStops(ctx context.Context, pane string, a host.Agent, live bool) bool
}

// paneOwner is who acts in the pane of m's session from here. a is the live row of the session: a pane with none, or
// whose row names no agent, is a Claude Code's. An interrupt has no message: m is only the session.
func (n *Node) paneOwner(m paneSend, a host.Agent) paneOwner {
	m.kind = cmp.Or(a.Agent, "claude")
	return n.cli(m.kind).owner(m)
}

// sendToCodexApp hands the message to the app-server that runs the thread: a turn, or a steer of the running one.
func (n *Node) sendToCodexApp(ctx context.Context, id string, msg agentexec.Delivery, steer bool) error {
	return telemetry.NodeSendOf(ctx).Via("codex_app").Handed(n.sendCodexInput(ctx, id, msg.Text, msg.Images, codexInputOptions{steer: steer}))
}

// paneSend is one message on its way into the pane of an agent, a kind, after the admission every message shares.
type paneSend struct {
	n        *Node
	id, kind string
	msg      agentexec.Delivery // the message as it was sent
	skills   string             // the instructions of the skills it names, "" for none
	opts     sendOpts
}

// send puts the message into the pane of an agent with no steps of its own: the host's prompt takes it or refuses.
func (p paneSend) send(ctx context.Context, pane string) error {
	n := p.n
	if err := n.enterPane(ctx, p.id, pane, p.kind, p.opts); err != nil {
		return err
	}
	text, err := n.withSkillsAndImages(ctx, p.id, p.msg.Text, p.msg, p.skills)
	if err != nil {
		return err
	}
	telemetry.NodeSendOf(ctx).Via("terminal").Mark("preflight_done", true)
	if err := n.promptFailed(p.id, pane, n.prompt(ctx, pane, text)); err != nil {
		return err
	}
	n.promptTyped(ctx, p.id, pane, text, false)
	return nil
}

// escStops: an agent whose turn is not judged here always gets the Esc (#10827).
func (paneSend) escStops(context.Context, string, host.Agent, bool) bool { return true }

// engineSwitchFirst has the user's own message msg to session id's agent in pane, a kind, carry out the switch it waits
// with (switchflow.Flow.First), before a Codex's app-server would take the message. handled says the message went that
// way, or was refused with nothing typed; ps is a switch to another launcher of the same engine, nil when none waits.
func (n *Node) engineSwitchFirst(ctx context.Context, id, pane, kind string, msg agentexec.Delivery, opts sendOpts) (ps *proto.PendingSwitch, handled bool, err error) {
	if !opts.ApplySwitch {
		return nil, false, nil
	}
	if ps, handled, err = n.switchingFor(opts).First(ctx, id, pane, kind, msg.Text, len(msg.Images) > 0); handled {
		err = telemetry.NodeSendOf(ctx).Via("terminal").Handed(err)
	}
	return ps, handled, err
}

// enterPane checks that pane takes a message for its agent, a kind, and interrupts the running turn first for a message
// that steers.
func (n *Node) enterPane(ctx context.Context, id, pane, kind string, opts sendOpts) error {
	if h, _ := n.hosts.Pane(pane); h != nil && !drivesScreen(h) {
		opts.Steer = false // botmux queues it as a turn of its own: no Escape to press, no screen to read (#36072)
	}
	if opts.Steer {
		opts.readBox = true // never press Escape into an unseen dialog (#5965)
	}
	opts.lockedSession = id
	if err := n.checkPaneFor(ctx, pane, kind, opts); err != nil {
		if opts.SwitchNow {
			n.switching().Drop(id, err) // a draft or a dialog: nothing typed, and no switch left waiting for the user
		}
		return err
	}
	if opts.Steer {
		return n.steerPane(ctx, id, pane, kind)
	}
	return nil
}

// withSkillsAndImages is text as it goes into a terminal: behind the instructions of the skills msg names (skills, ""
// for none), before the pictures of msg, saved here, and with no control character a host's paste would act on.
func (n *Node) withSkillsAndImages(ctx context.Context, id, text string, msg agentexec.Delivery, skills string) (string, error) {
	if skills != "" {
		// Recheck after pane readiness work; do not carry a selection across a changed environment.
		if _, err := n.sessionSelectedSkills(ctx, id, msg.Text); err != nil {
			return "", err
		}
		text = skills + "\n\n" + text
	}
	paths, err := n.saveImages(msg.Images)
	if err != nil {
		return "", err
	}
	if len(paths) > 0 {
		// In a tag so it never mixes with what the user typed; the phone shows these as thumbnails.
		text = n.attachSavedImages(text, paths, msg.Images)
	}
	return inertControls(text), nil // as the host pastes it (hostPrompt): the box and the transcript are matched against it
}

// promptFailed is what a prompt to pane that failed with err answers, nil when it did not fail: the refusal when the host
// typed nothing, else that the message may have arrived. A pane found without its agent is reconciled first.
func (n *Node) promptFailed(id, pane string, err error) error {
	n.reconcilePromptFailure(pane, err)
	if r := deliveryRefusal(err); r != nil {
		log.Printf("send %s: the host refused it, nothing typed: %v", id, err) // which check refused, in its words
		return r
	}
	return uncertain(err)
}

// promptTyped registers text as the message now in pane. followed: the send runs on to look for it (#36087).
func (n *Node) promptTyped(ctx context.Context, id, pane, text string, followed bool) {
	n.execution().Input().Typed(pane, text)
	telemetry.NodeSendOf(ctx).Wrote(followed)
	n.lostFirst.clear(id) // the message the start could not deliver went in now, or another one
}

func (n *Node) refreshFinishedHerdrPane(pane string) { n.refreshPaneAfterExit(pane, true) }

// refreshExitedPane also clears a non-herdr shell-only agent; its live terminal pane stays in the layout.
func (n *Node) refreshExitedPane(pane string) { n.refreshPaneAfterExit(pane, false) }

func (n *Node) refreshPaneAfterExit(pane string, herdrOnly bool) {
	h, _ := n.hosts.Pane(pane)
	if h, ok := h.(*herdrHost); ok {
		h.NamedSessions().EvictPane(pane)
		n.codexWaitEnded(n.panes.EvictPane(n.paneGrants(), pane))
	} else if herdrOnly {
		return
	} else {
		n.codexWaitEnded(n.panes.EvictAgent(n.paneGrants(), pane))
	}
	n.panesChanged()
	n.notifySessionsSoon()
	if n.events != nil {
		n.events.Poke(false)
	}
}

func (n *Node) reconcilePromptFailure(pane string, err error) {
	if errors.Is(err, errShellOnly) {
		n.refreshExitedPane(pane)
	} else if errors.Is(err, errTerminalFinished) {
		n.refreshFinishedHerdrPane(pane)
	}
}

// promptClaude is the Claude-only entry for queue re-entry and delivery retries.
// Ordinary sends normalize before starting their transcript watch; this also keeps
// those later host and paste deliveries in the same model-input mode.
func (n *Node) promptClaude(ctx context.Context, pane, text string) error {
	return n.prompt(ctx, pane, claude.EscapeMessageText(text))
}

// prompt submits text to the agent in a pane. A host only prompts agents it detects (herdr); for the others (a compatible CLI)
// the text is pasted into the pane and enter pressed, only while a program other than a shell runs in front of it
// (typeable).
func (n *Node) prompt(ctx context.Context, pane, text string) error {
	err := n.hostPrompt(ctx, pane, text)
	if err == nil || !errors.Is(err, host.ErrNoAgent) {
		return err
	}
	if err := n.typeable(ctx, pane); err != nil {
		return err
	}
	paste := pasteStart + inertControls(text) + pasteEnd
	if err := n.sendText(ctx, pane, paste); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond) // the TUI takes the pasted text before the enter that submits it
	return n.sendKeys(ctx, pane, "enter")
}

// errShellOnly: the pane runs nothing but a shell in front (its agent exited), which would run typed text as a
// command; nothing was typed (#1185).
var errShellOnly = errors.New("only a shell in the pane")

// typeable: a pane whose agent the host does not know takes typed text only while a program other than a shell runs
// in front of it. The shell itself is in front once the agent exits, so "any process" is not enough, and pasting does
// not help: the enter after it runs the whole paste. A host that cannot say, or a failed check, types nothing.
func (n *Node) typeable(ctx context.Context, pane string) error {
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return err
	}
	f, ok := h.(host.ForegroundNamer)
	if !ok {
		return host.Mark(fmt.Errorf("%s cannot say what runs in %s", h.Kind(), pane), host.ErrNotDelivered)
	}
	names, err := f.PaneForeground(ctx, ref)
	if err != nil {
		return host.Mark(fmt.Errorf("cannot check what runs in %s: %w", pane, err), host.ErrNotDelivered)
	}
	for _, name := range names {
		if !shellProgram(name) {
			return nil
		}
	}
	return host.Mark(host.Mark(fmt.Errorf("no agent runs in %s, only %q", pane, names), host.ErrNotDelivered), errShellOnly)
}

func (n *Node) saveImages(images []proto.Image) ([]string, error) {
	return workspace.SaveMessageImages(n.dir, time.Now(), newUUID, images)
}

// attachOriginalImageNotes and keepImagePaths delegate to workspace.OriginalImageValidator;
// no space after ":" so older Claude Code never splits pasted lines into duplicate attachments (#4361).
const imagePathLine = "path:"

func (n *Node) originalImages() workspace.OriginalImageValidator {
	return workspace.NewOriginalImageValidator(n.dir, n.home, n.resolvePath, n.realPath)
}

func (n *Node) attachOriginalImageNotes(text string, images []proto.Image) string {
	return n.originalImages().AttachOriginalImageNotes(text, images)
}

func (n *Node) ensureOriginalImageNotes(text string, persist bool, images []proto.Image) (string, []proto.Image) {
	return n.originalImages().AttachEnsuredOriginalImageNotes(text, persist, time.Now(), newUUID, images)
}

func (n *Node) attachSavedOriginalImageNotes(text string, savedPaths []string, images []proto.Image, allowFallback bool) string {
	return n.originalImages().AttachSavedOriginalImageNotes(text, savedPaths, images, allowFallback)
}

func (n *Node) attachSavedImages(text string, paths []string, images []proto.Image) string {
	return n.originalImages().AttachSavedImages(text, paths, images)
}

func keepImagePaths(text string) string { return workspace.KeepImagePaths(text, imagePathLine) }

func (n *Node) keys(ctx context.Context, id string, keys []string, text string) error {
	if err := n.switching().Refusal(id); err != nil { // a launcher switch, maybe on the last connection's Node
		return err
	}
	n.listPolicy.Suggestions().Drop(id) // whatever goes in replaces or sends it
	pane, err := n.paneFor(ctx, id)
	if err != nil {
		return err
	}
	if text != "" && !n.canTypeText(pane) {
		// A host that cannot type without submitting: text and then enter is a prompt; anything else was refused
		// before any key was pressed (typingRefusal).
		if len(keys) != 1 || keys[0] != "enter" {
			return refusal(cannotType, cannotTypeMessage, nil)
		}
		err := n.hostPrompt(ctx, pane, text)
		if r := deliveryRefusal(err); r != nil {
			return r
		}
		return err
	}
	if text != "" {
		if err := n.sendText(ctx, pane, text); err != nil {
			return err
		}
	}
	if len(keys) > 0 {
		return n.sendKeys(ctx, pane, keys...)
	}
	return nil
}
