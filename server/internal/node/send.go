package node

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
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
		if len(sess.Queued) == 0 && (sess.Status == proto.StatusIdle || sess.Status == proto.StatusDone) {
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
				if h, _, ok := n.runtimes.belongs(id); ok && h != nil && h.agent() == agyAgent {
					return nil
				}
			}
			// Other busy sessions (Codex, generic runtime, terminal) receive one non-StopUser turn
			// interrupt and ask the manager to retry delivery once the session settles.
			if opt.Interrupt {
				if err := n.a2aInterruptBusy(ctx, id); err != nil {
					return a2aBusy()
				}
				return a2aTurnInterrupted()
			}
			return a2aBusy()
		}
		if len(sess.Queued) != 0 {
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
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	return p != nil && p.alive() && p.agent == "claude"
}

// a2aInterruptBusy interrupts an active non-urgent turn without recording StopUser so the
// session stays eligible for immediate urgent A2A delivery once it settles.
func (n *Node) a2aInterruptBusy(ctx context.Context, id string) error {
	if h, _, ok := n.runtimes.belongs(id); ok && h != nil {
		return n.assistantInterruptRuntime(ctx, id)
	}
	if n.codexJoined(id) || n.externalCodex(id) {
		return n.interruptCodex(ctx, id)
	}
	if n.isAssistantSession(id) {
		return n.assistantInterrupt(id)
	}
	if _, live := n.agent(id); !live {
		if handled, err := n.interruptOutside(ctx, id); handled {
			return err
		}
	}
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
	if err := n.waitCheckpoint(ctx, id); err != nil {
		return err
	}
	telemetry.NodeSendOf(ctx).Mark("checkpoint_waited", true)
	if exitCommand(text) {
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
	if isGuest, isRoom, _, _, _ := n.guestSessionInfo(id, ""); isGuest {
		if isRoom {
			return errRoomRecord
		}
		return errGuestAgent
	}
	if err := n.a2aSendReady(ctx, id); err != nil {
		return err
	}
	if opts.WaitForEffort {
		if change := n.switches().effortChange(id); change.target != "" {
			if n.effortPaneStillLive(ctx, id, change.pane) {
				return change.refusal()
			}
			n.switches().setEffortChange(id, effortChange{})
			n.notifySessionsSoon()
		}
	}
	selectionText := text
	if opts.SwitchNow {
		// The assistant's agent_switch (#5973): the switch it picked goes with this message now, or nothing does
		// (launcher_switch.go switchNowRefusal). Anything but a running Claude Code agent with that switch waiting is
		// refused here, before a path below could type the message on the launcher the agent runs on.
		if err := n.switchNowReady(ctx, id); err != nil {
			return err
		}
		opts.ApplySwitch = true
	}
	sendCodex := func() error {
		return telemetry.NodeSendOf(ctx).Via("codex_app").Handed(n.sendCodexInput(ctx, id, text, images, codexInputOptions{steer: opts.Steer}))
	}
	if route, ok := sessionRouteFrom(ctx); ok && route.Kind == proto.SessionRouteAppServer {
		return sendCodex()
	}
	if handled, err := n.sendCreatedCodexApp(ctx, id, text, images, opts.Steer); handled {
		return telemetry.NodeSendOf(ctx).Via("codex_app").Handed(err)
	}
	if route, ok := sessionRouteFrom(ctx); !ok || route.Kind != proto.SessionRouteTerminal {
		if n.externalCodex(id) {
			if n.codexResumable(ctx, id) { // nothing runs it: a stopped agent takes no messages (stopped.go, #4754)
				return n.stoppedRefusal(id)
			}
			return sendCodex()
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
	n.dropSuggestion(id)
	if exitCommand(text) && len(images) == 0 && !n.isAssistantSession(id) && !n.runtimeAssistant(id) {
		return n.exitAgent(ctx, id)
	}
	pane, err := n.paneFor(ctx, id)
	if err != nil {
		ctx = n.withResumeHost(ctx, id)
	}
	if err != nil && (n.codexPath(id) != "" || n.traexPath(id) != "") {
		return n.stoppedRefusal(id) // a stopped Codex or TRAE CLI takes no messages (stopped.go, #4754)
	}
	kind := "claude"
	if err == nil {
		if a, ok := n.agent(id); ok && a.Agent != "" {
			kind = a.Agent
		}
		// The switch the user picked, which their own message carries out (launcher_switch.go, engine_switch.go), read
		// once for the turn. One kept with the record waits for the hub's copy of it after a node restart.
		var ps *proto.PendingSwitch
		if opts.ApplySwitch && (kind == "claude" || kind == "codex") {
			_ = n.state.loaded(ctx)
			ps = n.pendingSwitch(id)
		}
		if ps != nil && ps.Agent != "" {
			// The user's own message carries out the switch to the other engine they picked (engine_switch.go): the
			// agent is quit and the other engine started in the same terminal with the message behind a handoff, before
			// a Codex's app-server would take the message. While the agent is busy the message goes to it as always and
			// the switch waits; a failed switch is dropped with nothing typed.
			if handled, err := n.applyEngineSwitch(ctx, id, pane, kind, *ps, text, images, opts); handled {
				return telemetry.NodeSendOf(ctx).Via("terminal").Handed(err)
			}
		}
		if kind == "codex" {
			// On the default terminal route a modern Codex still runs its thread on the shared
			// app-server daemon (codex_daemon.go). While a turn is active, steer there or
			// use thread/queue/add so session.send answers {queued:true} at once and the
			// projected queue renders the row + Send now; typing it into the TUI would block the
			// echo until turn end (#21867 real-UI acceptance). An idle session keeps the terminal
			// path below, and a route whose pane lease is gone stays route_unavailable (#18551).
			useQueue, derr := n.codexTerminalQueueDispatch(ctx, id, kind)
			if derr != nil {
				return derr
			}
			if useQueue {
				return sendCodex()
			}
		}
		if route, ok := sessionRouteFrom(ctx); (!ok || route.Kind != proto.SessionRouteTerminal) && kind == "codex" && n.codexJoined(id) {
			// On its app-server (codex_daemon.go): a turn or a steer, nothing typed — a draft in its box stays as it is.
			return sendCodex()
		}
		if kind == "claude" && ps != nil && ps.Agent == "" {
			n.leaveLimitQuestion(ctx, id, pane) // the switch moves it off its usage limit: Claude Code's question about it goes
		}
		if h, _ := n.hosts.Pane(pane); h != nil && !drivesScreen(h) {
			opts.Steer = false // botmux queues it as a turn of its own: no Escape to press, no screen to read (#36072)
		}
		if opts.Steer || (kind == "claude" && host.ParsePane(pane).Kind == host.Tmux && ownerDeliveryOf(ctx) != nil) {
			// Never press Escape or send an outside owner's go-ahead into an unseen dialog (#5965).
			opts.readBox = true
		}
		if err := n.checkPaneFor(ctx, pane, kind, opts); err != nil {
			if opts.SwitchNow {
				n.dropSwitchNow(id, err) // a draft or a dialog: nothing typed, and no switch left waiting for the user
			}
			return err
		}
		if opts.Steer {
			if err := n.steerPane(ctx, id, pane, kind); err != nil {
				return err
			}
		}
		switched := false
		if kind == "claude" && ps != nil && ps.Agent == "" { // one to the other engine waits, above
			// The user's own message carries out the switch to another launcher they picked (launcher_switch.go): the
			// agent is quit and resumed there, in the same terminal, and the message goes to it. While the agent is busy
			// the message goes on the launcher it runs on and the switch waits; a failed switch is dropped with nothing
			// typed. The assistant's (switch_now) is refused then instead, and dropped.
			if pane, switched, err = n.applySwitch(ctx, id, pane, *ps, opts.SwitchNow); err != nil {
				return err
			}
		}
		if kind == "claude" && !switched && !opts.SwitchNow {
			if switched, err = n.refreshManagedLauncher(ctx, id, pane); err != nil {
				return err
			}
		}
		// A restarted Claude may have come up behind a dialog: the text would answer it.
		if switched {
			if err := n.checkPaneFor(ctx, pane, "claude", sendOpts{}); err != nil {
				return err
			}
		}
	} else {
		if opts.SwitchNow { // gone since switchNowReady: nothing below would carry the switch out
			return n.switchNowDropped(id, refusal(proto.CodeSwitchUnsupported, fmt.Sprintf("session %s is not running in one of Persona's terminals: there is no agent to switch (%v)", id, err), nil))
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
		pane = s.PaneID
		// start returns early when Claude comes up blocked (a dialog of its own): the text would answer it.
		if err := n.checkPaneFor(ctx, pane, "claude", sendOpts{}); err != nil {
			return err
		}
	}
	// A first send after reconnect must see the recorded pick. A busy Claude
	// still gets the message through its own input queue.
	if n.modelQueuePane(id, pane, kind) && n.state.loaded(ctx) == nil {
		if modelErr := n.applyQueuedModelLocked(ctx, id); modelErr != nil {
			// A command whose delivery was uncertain may still be in the box.
			if err := n.checkPaneFor(ctx, pane, kind, sendOpts{readBox: true}); err != nil {
				return err
			}
		}
	}
	if kind == "claude" {
		// A queued ultracode switch goes in before this message while Claude rests; at work, the message joins Claude's
		// own queue and the switch waits for the turn to end (ultracode.go). Whatever becomes of the switch (its
		// ultracode_note says), the message is sent: only a command that may still sit in the input box is not typed
		// over.
		if typed, err := n.applyUltracode(ctx, id, pane); typed && err != nil {
			if err := n.ultracodeBoxClear(ctx, pane); err != nil {
				return err
			}
		}
	}
	// A switch to Claude Code whose first message a dialog held back (engine_switch.go): its handoff goes in front of
	// this message, whoever sends it, and is cleared once the message is in. One the session got a message since (typed
	// at the computer, or one sent with it whose arrival was not confirmed) or that it works without is dropped instead:
	// put in front again, it would come twice or after the conversation went on.
	var handoff *pendingHandoff
	if kind == "claude" {
		if st, ok := n.state.get(id); ok && st.PendingHandoff != nil {
			handoff = st.PendingHandoff
			if a, _ := n.agent(id); a.AgentStatus == proto.StatusWorking || n.promptedSince(id, handoff.At) {
				n.logf("session %s: its pending handoff is dropped: the session got a message since", id)
				n.dropHandoff(id, handoff)
				handoff = nil
			} else {
				text = handoff.message(text)
			}
		}
	}
	if len(selected) > 0 {
		// Recheck after pane readiness work; do not carry a selection across a changed environment.
		if _, err := n.sessionSelectedSkills(ctx, id, selectionText); err != nil {
			return err
		}
		text = selectedSkillInstructions(selected) + "\n\n" + text
	}
	paths, err := n.saveImages(images)
	if err != nil {
		return err
	}
	if len(paths) > 0 {
		// In a tag so it never mixes with what the user typed; the phone shows these as thumbnails.
		text = strings.TrimSpace(text) + "\n\n<attached_images>\n" + strings.Join(paths, "\n") + "\n</attached_images>"
	}
	text = inertControls(text) // as the host pastes it (hostPrompt): the box and the transcript are matched against it
	var watch *promptWatch
	if kind == "claude" {
		text = claudeMessageText(keepImagePaths(text))
		watch = n.watchPrompt(id, text) // where the transcript ends before the typing: what comes after may be this (sendsafe_submit.go)
	}
	wasWorking := false
	if current, ok := n.agent(id); ok {
		wasWorking = current.AgentStatus == proto.StatusWorking
	}
	telemetry.NodeSendOf(ctx).Via("terminal").Mark("preflight_done", true)
	typedAt := time.Now()
	if kind == "codex" && codexWaitsForPaste() && host.ParsePane(pane).Kind != host.Botmux {
		// On Windows the paste reaches Codex as key presses and a timed Enter can land among them: Enter only once the
		// box shows the whole message (codex_windows_send.go, #19710).
		err = n.codexPasteSubmit(ctx, pane, text)
	} else {
		err = n.prompt(ctx, pane, text)
		if hostSaysBlocked(err) && kind == "claude" {
			// The host's blocked can lag a screen that shows no dialog (effort_picker.go). A dialog seen meanwhile is
			// refused as that dialog: nothing typed.
			if err = n.promptPastStaleBlock(ctx, pane, text, err); rpcCode(err) == screen.DialogOpen {
				log.Printf("send %s: the host refused it, nothing typed: %v", id, err)
				return err
			}
		}
		if errors.Is(err, host.ErrAgentBlocked) && (kind == "codex" || kind == traexAgent) {
			// herdr refuses to prompt a Codex with an async question open; its box (checked above) takes the message.
			err = n.codexType(ctx, pane, text, func(draft, pasted string) bool { return stillPrompted(draft, pasted) || codexPasted(draft, pasted) })
		}
	}
	if errors.Is(err, errTerminalFinished) {
		n.refreshFinishedHerdrPane(pane)
	}
	if r := deliveryRefusal(err); r != nil {
		log.Printf("send %s: the host refused it, nothing typed: %v", id, err) // which check refused, in its words
		return r
	}
	if err == nil {
		if (kind == "codex" || kind == traexAgent) && host.ParsePane(pane).Kind != host.Botmux {
			if err := n.codexSubmitted(ctx, pane); err != nil {
				return err
			}
		}
		n.execution().Input().Typed(pane, text)
		// a Claude's send runs on to the look at the transcript below (#36087)
		telemetry.NodeSendOf(ctx).Wrote(kind == "claude")
		n.lostFirst.clear(id) // the message the start could not deliver went in now, or another one
		if kind == "claude" {
			confirmed, err := n.afterPrompt(ctx, id, pane, text, typedAt, watch) // sendsafe_submit.go
			if err == nil && confirmed && wasWorking {
				// A queue receipt belongs to this follow-up. Only the explicit
				// queue action may press the CLI's send-now keys.
				path := n.transcriptPath(id)
				if st, err := os.Stat(path); err == nil && slices.Contains(n.metaNow(path, st).queue, text) {
					markSendQueued(ctx)
				}
			}
			if owner := ownerDeliveryOf(ctx); owner != nil && host.ParsePane(pane).Kind == host.Tmux {
				if err == nil && !confirmed {
					err = uncertain(errors.New("消息已经打进电脑上的 tmux，但会话记录里没有看到它：先在电脑上看一眼再决定要不要重发。"))
				}
				if err == nil {
					owner.as, owner.reason = deliveredUserInput, "" // typed and confirmed in the outside Claude's tmux pane (#5965)
				}
			}
			if handoff != nil && err == nil {
				n.dropHandoff(id, handoff) // in with this message (not when that is not known: promptedSince tells then)
			}
			telemetry.NodeSendOf(ctx).Confirmed(confirmed, err)
			return err
		}
	}
	return uncertain(err)
}

func (n *Node) refreshFinishedHerdrPane(pane string) {
	h, _ := n.hosts.Pane(pane)
	if h, ok := h.(*herdrHost); ok {
		n.evictHerdrPane(h, pane)
		n.panesChanged()
		n.notifySessionsSoon()
		if n.events != nil {
			n.events.Poke(false)
		}
	}
}

// promptClaude is the Claude-only entry for queue re-entry and delivery retries.
// Ordinary sends normalize before starting their transcript watch; this also keeps
// those later host and paste deliveries in the same model-input mode.
func (n *Node) promptClaude(ctx context.Context, pane, text string) error {
	return n.prompt(ctx, pane, claudeMessageText(text))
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
	if len(images) == 0 {
		return nil, nil
	}
	dir := filepath.Join(n.dir, "uploads", time.Now().Format("2006-01-02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	var paths []string
	for _, img := range images {
		data, err := base64.StdEncoding.DecodeString(img.Data)
		if err != nil {
			return nil, fmt.Errorf("bad image data: %w", err)
		}
		ext := ".jpg"
		switch img.Mime {
		case "image/png":
			ext = ".png"
		case "image/heic":
			ext = ".heic"
		case "image/gif":
			ext = ".gif"
		case "image/webp":
			ext = ".webp"
		}
		p := filepath.Join(dir, newUUID()[:8]+ext)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, nil
}

// imagePathLine starts the line that repeats a photo's path in an <attached_images> block as text (keepImagePaths).
// No space after the colon: older Claude Code (2.1.296) cuts a pasted line at every space before "/" and attaches each
// piece that is an image path, so "path: <path>" attached the picture a second time (#4361). Messages sent before
// still have "path: <path>"; the apps read both.
const imagePathLine = "path:"

// keepImagePaths gives each path in the <attached_images> block that ends text (the node's own, or one a client wrote
// after uploading the photos itself, as Android's composer does) a second line, "path:<path>". Claude Code's paste
// turns a line that is only a path to a readable image into an `[Image #n]` and drops it. The path: line stays text on
// Claude Code 2.1.316 and later, so the agent keeps the path; older versions drop it without attaching anything (they
// tell the model the picture's source path themselves). The apps take only lines starting with "/" or "~" as photos. A
// block with any other line (prose that ends in the tag, or path: lines already added) is left as it is. With words
// before it, the block makes Claude fold the paste into a `[Pasted text #n]` placeholder (longPaste).
func keepImagePaths(text string) string {
	const open = "<attached_images>"
	rest, ok := strings.CutSuffix(strings.TrimRight(text, " \t\r\n"), "</attached_images>")
	i := strings.LastIndex(rest, open)
	if !ok || i < 0 || strings.TrimSpace(rest[i+len(open):]) == "" {
		return text
	}
	var b strings.Builder
	b.WriteString(rest[:i+len(open)] + "\n")
	for _, l := range strings.Split(rest[i+len(open):], "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		if !filepath.IsAbs(l) && !strings.HasPrefix(l, "~") {
			return text
		}
		b.WriteString(l + "\n" + imagePathLine + l + "\n")
	}
	return b.String() + "</attached_images>"
}

func (n *Node) keys(ctx context.Context, id string, keys []string, text string) error {
	if err := n.switchingRefusal(id); err != nil { // a launcher switch, maybe on the last connection's Node
		return err
	}
	n.dropSuggestion(id) // whatever goes in replaces or sends it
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
