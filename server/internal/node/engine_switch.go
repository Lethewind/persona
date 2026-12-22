package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// Switching a running terminal Agent between Claude Code and Codex (#5054, docs/integrations/claude-integration.md
// "Switching a running Agent to another engine", docs/protocol/protocol.md "Switching a running Agent to another
// engine"). It is the launcher switch of launcher_switch.go (#5035) with a launcher of the other engine: picked, it is
// kept as the session's pending switch, now naming the engine it moves to (pending_switch.agent); the user's next
// message from the chat carries it out inside its turn. The agent is quit in its terminal and the other engine started
// in the same shell, with the message behind a handoff of the conversation so far (engine_handoff.go). When the
// conversation ran on that engine before, the session it ran in then (the parked one) is resumed instead, with only
// what happened meanwhile in front of the message; one that cannot be resumed (another profile holds it, something has
// it open, its files are gone) gives way to a fresh session with the whole handoff.
//
// One conversation, one row: the session running it now carries its earlier stretches (Session.engine_history, kept
// in its state record), and the session list leaves out every session named there. They stay on disk, readable and
// resumable, and a switch back resumes the most recent one of that engine.
//
// What fails is rolled back as #5035 does: a parked session that does not come up gives way to a fresh one once; a
// start of the other engine that does not come up has its pane cleared, the agent resumed on its own launcher in the
// same shell (switch_failed), or stopped when even that does not come up (switch_failed_stopped). A failed switch is
// dropped, and its message refused with nothing typed and its words kept by the client. Only a start that certainly
// never got the message falls back so: one that may have it (codex-start read it, a claude was typed it) ends the
// switch where it is, the message answered as not known to have gone, so it never runs twice (unconfirmedSwitch). The
// parked session is held as switching while the switch resumes it (resumeParked): no second writer of it starts.
//
// Only text goes over: a message with photos is refused (switch_unsupported) and the switch waits, rather than the
// photos being lost on the way. Effort is the one picked only (the engines' levels differ); the permission mode goes
// where the other engine has it (plan, and bypassPermissions between Claude Code and Codex).

// engineSwitchBudget bounds a switch to the other engine from the first Ctrl+C on: up to three starts where the
// launcher switch has two (the parked session, a fresh one, the agent back on its own launcher), each within
// switchStartWait, with the quit and the panes cleared between them. With the checks before the quit
// (switchProbeWait) and the handoff it builds before the quit, it stays under the hub's wait for a message with
// apply_switch (switchSendWait, 8 minutes).
const engineSwitchBudget = switchBudget + 30*time.Second

// engineHistoryKey carries the conversation's earlier stretches into the start a switch makes (withEngineHistory): the
// start writes them on the new session's record (control.go, codex_start.go), so the list never shows the session
// started and the one it continues as two rows.
type engineHistoryKey struct{}

// engineOwnLauncher is the launcher session id runs on with engine, and whether that is known: a Claude Code
// session's as ownLauncher says, a Codex or Antigravity session's from its record (Persona started or resumed it);
// else the engine's own name, not known.
func (n *Node) engineOwnLauncher(id, engine string) (string, bool) {
	return modelswitch.EngineOwnLauncher(planHost(n), id, engine)
}

// hasAgyCLILauncher reports whether launcher can run the Antigravity CLI in a terminal pane on this computer.
func (n *Node) hasAgyCLILauncher(ctx context.Context, launcher string) bool {
	return modelswitch.HasAgyCLILauncher(ctx, planHost(n), launcher)
}

// launcherEngine is the agent launcher runs, for a pick (launcherModes): one this computer has, not a runtime's
// (except the Antigravity CLI, which runs in a terminal pane when discovered alongside its companion).
// Checked in this order so no word that is not a launcher is ever run by a probe.
func (n *Node) launcherEngine(ctx context.Context, launcher string) (string, error) {
	return modelswitch.LauncherEngine(ctx, planHost(n), launcher)
}

// resolveInteractivePlan classifies an interactive terminal launcher through
// agentexec.Rules.Resolve. The node keeps its full interactive evidence chain
// (launcherModelsAgent: explicit type, built-in names, a managed row, work-agent
// kind, the Codex/runtime catalog, the cached probe, then the Claude default) as
// the probe, so its precedence and its never-fail Claude fallback are unchanged;
// agentexec owns the purpose and the adapter key the start path converges on.
func (n *Node) resolveInteractivePlan(ctx context.Context, launcher string) (agentexec.LaunchPlan, error) {
	return modelswitch.ResolveInteractivePlan(ctx, planHost(n), launcher)
}

// enginePlan is what carrying out a switch to the other engine needs, all of it worked out before the agent is quit.
type enginePlan struct {
	a   host.Agent
	h   host.Host
	ref host.PaneRef
	// from and to are the engines ("claude", "codex"); own is the launcher the session runs on, the one a rollback
	// resumes it on.
	from, to, own string
	// cwd is the conversation's directory: where a fresh session of the other engine starts.
	cwd string
	// legs are the conversation's earlier stretches, as the session's record has them.
	legs []proto.EngineLeg
	// parked is the earlier session of the other engine that a switch back resumes ("" for a fresh one), its stretch's
	// index in legs and its own directory.
	parked    string
	parkedLeg int
	parkedCwd string
	// model is the model the handoff names: the one picked, else the one the launcher names for itself ("" when
	// neither says). fresh and resume are what the starts run with.
	model         string
	fresh, resume modelExecution
}

// planEngineSwitch checks the switch ps of session id to the engine ps.Agent and works out how to carry it out: the
// session (switchSession), its own launcher, the conversation's directory, the launcher picked and the parked
// session to resume, when there is one that can be.
func (n *Node) planEngineSwitch(ctx context.Context, id string, ps proto.PendingSwitch) (*enginePlan, error) {
	p, err := modelswitch.PlanEngineSwitch(ctx, planHost(n), id, ps)
	if err != nil {
		return nil, err
	}
	return &enginePlan{
		a: p.A, h: p.H, ref: p.Ref, from: p.From, to: p.To, own: p.Own, cwd: p.Cwd,
		legs: p.Legs, parked: p.Parked, parkedLeg: p.ParkedLeg, parkedCwd: p.ParkedCwd,
		model: p.Model, fresh: modelExecution{Execution: p.Fresh}, resume: modelExecution{Execution: p.Resume},
	}, nil
}

// agyCwd is the directory an Antigravity terminal session runs in.
func (n *Node) agyCwd(id string, a host.Agent) string {
	return modelswitch.AgyCwd(planHost(n), id, a)
}

// agyParked says whether parked Antigravity leg id (agy-<uuid>) can be resumed in a terminal pane: its directory and
// why not ("" when it can).
func (n *Node) agyParked(ctx context.Context, id, fallbackCwd string) (cwd, why string) {
	return modelswitch.AgyParked(planHost(n), id, fallbackCwd)
}

// codexCwd is the directory Codex session id runs in: its record's, else the one its rollout's session_meta names.
func (n *Node) codexCwd(id string) string {
	if st, ok := n.state.get(id); ok && st.Cwd != "" {
		return st.Cwd
	}
	if src, ok := n.codexSource(id); ok && src.path != "" {
		return metaOf(src.home, src.path).cwd
	}
	if p := n.codexPath(id); p != "" {
		return metaOf(n.codexHome(), p).cwd
	}
	return ""
}

// checkEngineLauncher checks that launcher can start engine to on this computer (with model, when one is given).
func (n *Node) checkEngineLauncher(ctx context.Context, launcher, to, model string) error {
	return modelswitch.CheckEngineLauncher(ctx, planHost(n), launcher, to, model)
}

// launcherDefaultModel is the model launcher names for itself, as its list says ("" when it names none).
func (n *Node) launcherDefaultModel(launcher string) string {
	return modelswitch.LauncherDefaultModel(planHost(n), launcher)
}

// claudeParked says whether Claude Code session id, the conversation's earlier stretch, can be resumed through the
// launcher ps picks: its directory, the model to resume with, and why not ("" when it can). It needs its transcript,
// its project's folder, nothing having it open, and a launcher whose config directory holds its newest copy
// (checkSwitchConfigDir); without a model picked, one the launcher runs by default that can be seen, unless the session
// ran on that launcher (--resume brings back the model it ran last, #2487).
func (n *Node) claudeParked(ctx context.Context, id string, ps proto.PendingSwitch) (cwd, model, why string) {
	return modelswitch.ClaudeParked(ctx, planHost(n), id, ps)
}

// codexParked says whether Codex thread id, the conversation's earlier stretch, can be resumed through launcher: its
// directory and why not ("" when it can). Nothing may have it open (codexResumable), and the launcher must run Codex
// in the home the thread is in (codexResumeLauncher).
func (n *Node) codexParked(ctx context.Context, id, launcher string) (cwd, why string) {
	return modelswitch.CodexParked(ctx, planHost(n), id, launcher)
}

// engineBusy says why a switch of session id (on engine from) waits for a later message, "" when it can go now: a
// Claude Code agent as switchBusy says; a Codex one that works (and not only by herdr's stale word, codexTurnOver),
// waits for the user, runs a turn on its app-server, or still starts; an Antigravity pane that works, waits for the
// user, just received a message (workSent), or still starts.
func (n *Node) engineBusy(ctx context.Context, id, from string) string {
	return modelswitch.EngineBusy(ctx, planHost(n), id, from)
}

// applyEngineSwitch carries out session id's pending switch ps to the other engine before the user's message is typed,
// inside send's turn (pane: the agent's; from: the engine it runs). handled false leaves the message to go as always:
// a switch that no longer applies (too old, on that engine already) is dropped, one of a busy agent waits. handled
// true: the switch was carried out and the message went in with it (nil), or the message is refused with nothing
// typed (a draft, photos, a failed switch, which is dropped).
func (n *Node) applyEngineSwitch(ctx context.Context, id, pane, from string, ps proto.PendingSwitch, text string, images []proto.Image,
	opts sendOpts) (bool, error) {
	if ps.Agent == from || time.Since(ps.At) > switchMaxAge {
		n.logf("session %s: switch to %s (launcher %s) picked %s dropped: on it already, or picked too long ago", id, engineName(ps.Agent),
			ps.Launcher, ps.At.Format(time.RFC3339))
		n.putPendingSwitch(id, nil)
		return false, nil
	}
	if why := n.engineBusy(ctx, id, from); why != "" {
		n.logf("session %s: switch to %s waits (%s); the message goes to %s", id, engineName(ps.Agent), why, engineName(from))
		return false, nil
	}
	if len(images) > 0 {
		return true, refusal(proto.CodeSwitchUnsupported, "a switch to the other engine takes the message's text only: send the words first and the photos after "+
			"the switch, or pick the current engine again to send them now", nil)
	}
	if err := n.checkPaneFor(ctx, pane, from, opts); err != nil { // as for any message: nothing done, the switch waits
		return true, err
	}
	defer n.markSwitching(id)()
	pctx, cancel := context.WithTimeout(ctx, switchProbeWait)
	plan, err := n.planEngineSwitch(pctx, id, ps)
	var backErr error // why the agent could not be brought back on its own launcher
	if err == nil && from == "claude" {
		_, _, backErr = n.checkSwitchLauncher(pctx, id, plan.own, "")
	}
	cancel()
	var full, delta string
	if err == nil {
		full, err = n.engineHandoff(handoffSpans(plan.legs, -1, id, from), from, ps.Agent, false)
	}
	if err == nil && plan.parked != "" {
		delta, err = n.engineHandoff(handoffSpans(plan.legs, plan.parkedLeg, id, from), from, ps.Agent, true)
	}
	if err != nil {
		n.logf("session %s: switch to %s (launcher %s) dropped: %v", id, engineName(ps.Agent), ps.Launcher, err)
		n.putPendingSwitch(id, nil)
		return true, asSwitchError(err, engineUnsupported)
	}
	prev, had := n.state.get(id)
	var r resumed // what a Claude Code agent runs with: its modes, the model to come back on (launcher_switch.go)
	var back modelExecution
	modeNow := prev.AppMode // a Codex agent's mode is its record's
	if from == "claude" {
		r, back = n.resumeWith(id, sendOpts{}), n.ranExecution(id, prev)
		modeNow = r.mode
	}
	mode := secgate.EngineSwitchMode(ps.Agent, modeNow, prev.DispatchReadonly)
	// The last look before the first Ctrl+C: the checks took a while, and a turn may have started, a dialog come up or
	// someone typed at the computer meanwhile.
	if why := n.engineBusy(ctx, id, from); why != "" {
		n.logf("session %s: switch to %s waits (%s); the message goes to %s", id, engineName(ps.Agent), why, engineName(from))
		return false, nil
	}
	if err := n.checkPaneFor(ctx, pane, from, sendOpts{}); err != nil {
		return true, err
	}
	row := proto.Session{SessionID: id, Cwd: plan.cwd, Launcher: ps.Launcher, Agent: ps.Agent, Status: proto.StatusIdle, Starting: true,
		StartedByPersona: had, UpdatedAt: time.Now().UTC(), WorkspaceID: plan.a.WorkspaceID, SessionPending: &proto.SessionPending{PendingSwitch: &ps}}
	row.SetEngineHistory(plan.legs)
	if !n.switches().begin(id, row) {
		n.logf("session %s: switch to %s refused: another one is under way", id, engineName(ps.Agent))
		return true, switchUnderWay()
	}
	defer func() {
		if serving := n.switches().end(id); serving != nil && serving != n {
			serving.notifySessions()
		}
		n.notifySessions()
	}()
	// The earlier session the switch resumes is held from before the first Ctrl+C until the switch ends: a message to
	// it and the user's Resume of it wait, so no second writer of its conversation starts (resumeParked). One the user's
	// Resume is starting right now is not resumed here: a fresh session takes the conversation.
	if plan.parked != "" {
		why := "it is being started right now"
		if n.switches().hold(plan.parked) {
			// Looked at again once held: one resumed elsewhere since the plan goes to a fresh session at once.
			if why = n.parkedNow(ctx, plan, ps); why == "" {
				defer n.switches().end(plan.parked)
			} else {
				n.switches().end(plan.parked)
			}
		}
		if why != "" {
			n.logf("session %s: its earlier %s session %s is not resumed (%s): a fresh one takes the conversation", id,
				engineName(ps.Agent), plan.parked, why)
			plan.parked = ""
		}
	}
	// From the first Ctrl+C on, on its own clock (launcher_switch.go).
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), engineSwitchBudget)
	defer cancel()
	c := &engineCarry{id: id, ps: ps, plan: plan, text: text, full: full, delta: delta, mode: mode, backMode: r.mode, backEffort: r.effort,
		back: back, backErr: backErr, prev: prev, had: had}
	newID, err := n.carryOutEngine(wctx, c)
	if err != nil {
		n.putPendingSwitch(id, nil) // dropped: nothing tries it again by itself
		return true, err
	}
	n.engineSwitched(wctx, c, newID)
	n.logf("session %s: the conversation now runs in %s session %s (launcher %s)", id, engineName(ps.Agent), newID, ps.Launcher)
	return true, nil
}

// engineCarry is one switch to the other engine being carried out: the session and its switch, the plan, the user's
// message and the two handoffs (full: the whole conversation; delta: what the parked session has not seen), the modes
// to start with and to come back with, and the record as it was.
type engineCarry struct {
	id                         string
	ps                         proto.PendingSwitch
	plan                       *enginePlan
	text, full, delta          string
	mode, backMode, backEffort string
	back                       modelExecution
	backErr                    error
	prev                       sessionState
	had                        bool
	// legs are the history the new session carries: the plan's, then this session's stretch until the switch began.
	legs []proto.EngineLeg
	// agyConv is the native Antigravity conversation UUID of the outgoing Antigravity pane, captured before quitting
	// so EngineHistory names the durable agy-<uuid> transcript and comeBack can resume it.
	agyConv string
}

// carryOutEngine quits session id's agent and starts the other engine in the same shell, as c says: the parked
// session resumed when there is one, else (or when that does not come up) a fresh session; after a start that did not
// come up it clears the pane and resumes the agent on its own launcher (not when backErr says it cannot be). It
// returns the session running the conversation now, or the refusal that says how it ended. Only a start that certainly
// never got the message falls back: one that may have it (unconfirmedStart) ends the switch where it is
// (unconfirmedSwitch), so the message never runs twice.
func (n *Node) carryOutEngine(ctx context.Context, c *engineCarry) (string, error) {
	p := c.plan
	a, h, ref := p.a, p.h, p.ref
	legID := c.id
	if p.from == agyAgent {
		if conv := n.agyConversation(c.id, a.PaneID); conv != "" {
			c.agyConv = conv
			legID = agyAgent + "-" + conv
		}
	}
	c.legs = append(slices.Clone(p.legs), proto.EngineLeg{SessionID: legID, Agent: p.from, Until: time.Now().UTC()})
	n.switches().carrying(c.id, legID)
	n.logf("session %s: switching from %s (launcher %s) to %s (launcher %s, model %q) in %s", c.id, engineName(p.from), p.own,
		engineName(p.to), c.ps.Launcher, p.model, a.PaneID)
	if quit, err := n.quitAgent(ctx, c.id, a.PaneID); err != nil || !quit {
		return "", refusal(proto.CodeSwitchNotStopped, fmt.Sprintf("the agent did not quit (%v); it runs on %s as before", err, p.own), nil)
	}
	shells, dir, err := n.shellAfterQuit(ctx, c.id, p.from, a, h, ref)
	if err != nil {
		n.logf("session %s: switch: %v", c.id, err)
		return "", refusal(proto.CodeSwitchFailedStopped, fmt.Sprintf("the agent quit, but its terminal did not come back to a shell prompt: %v", err), nil)
	}
	n.carryTodo(ctx, h, ref, a)
	if p.parked != "" {
		id, err := n.startEngine(ctx, c, &pendingHandoff{Text: c.delta, From: p.from, To: p.to, Model: p.model, Resumed: true}, shells, dir)
		if err == nil {
			return id, nil
		}
		if maybeDelivered(err) {
			return n.unconfirmedSwitch(ctx, c, id, "", err)
		}
		n.logf("session %s: its earlier %s session %s did not come up (%v): a fresh one takes the conversation", c.id, engineName(p.to), p.parked, err)
		if shells, dir, err = n.clearPane(ctx, c.id, a, h, ref); err != nil {
			n.logf("session %s: could not clear the terminal: %v", c.id, err)
			return "", refusal(proto.CodeSwitchFailedStopped, fmt.Sprintf("the earlier %s session did not come up, and the terminal did not come back to a shell prompt: %v",
				engineName(p.to), err), nil)
		}
	}
	fresh := &pendingHandoff{Text: c.full, From: p.from, To: p.to, Model: p.model}
	id, startErr := n.startEngine(ctx, c, fresh, shells, dir)
	if startErr == nil {
		return id, nil
	}
	if maybeDelivered(startErr) {
		return n.unconfirmedSwitch(ctx, c, id, fresh.message(c.text), startErr)
	}
	n.logf("session %s: %s did not come up on launcher %s: %v", c.id, engineName(p.to), c.ps.Launcher, startErr)
	err = c.backErr
	if err == nil {
		if shells, dir, err = n.clearPane(ctx, c.id, a, h, ref); err == nil {
			err = n.comeBack(ctx, c, shells, dir)
		}
	}
	if err != nil {
		n.logf("session %s: could not bring the agent back on launcher %s: %v", c.id, p.own, err)
		return "", refusal(proto.CodeSwitchFailedStopped, fmt.Sprintf("%s did not come up on launcher %s (%v), nor the agent again on %s (%v); it has stopped",
			engineName(p.to), c.ps.Launcher, startErr, p.own, err), nil)
	}
	n.logf("session %s: back on launcher %s", c.id, p.own)
	return "", refusal(proto.CodeSwitchFailed, fmt.Sprintf("%s did not come up on launcher %s (%v); the agent is back on %s", engineName(p.to),
		c.ps.Launcher, startErr, p.own), nil)
}

// startEngine starts the other engine in the switch's pane with handoff h and the user's words as its first message:
// the parked session resumed (h.Resumed), else a fresh one. It returns the new session's id ("" for a fresh Codex
// thread that did not show). What it wrote of a session that certainly did not get the message is put back (the parked
// session's record) or loses the history it was given (a fresh one's), so the list does not leave the session the
// switch comes back to out; one that may have it (unconfirmedStart) keeps what the start wrote. A claude that came up
// behind a dialog of its own has its first message held back (firstPrompt): the handoff waits on its record for the
// next message sent to it (PendingHandoff, send.go), so the words the user sends again do not go without it.
func (n *Node) startEngine(ctx context.Context, c *engineCarry, h *pendingHandoff, shells []string, dir string) (string, error) {
	p, ps := c.plan, c.ps
	prompt := h.message(c.text)
	cwd := p.cwd
	if h.Resumed {
		cwd = p.parkedCwd
	}
	// The conversation's history goes on the new record (control.go, codex_start.go).
	sctx, cancel := switchStartCtx(withEngineHistory(ctx, c.legs), p.a, p.h, p.ref, shells, dir, cwd)
	defer cancel()
	began := time.Now()
	id, err := p.parked, error(nil)
	fresh := p.fresh
	fresh.TaskInstructions, fresh.EnforceReadonly = c.prev.TaskInstructions, c.prev.DispatchReadonly
	switch {
	case p.to == agyAgent:
		launch, lerr := n.launcherFor(n.startKind(sctx))
		if lerr != nil {
			return "", lerr
		}
		resumeConv := ""
		exec := fresh
		if h.Resumed {
			resumeConv = strings.TrimPrefix(p.parked, agyAgent+"-")
			exec = p.resume
		}
		var s *proto.Session
		if s, err = n.startWorkAgentWithResume(sctx, launch, cwd, ps.Launcher, agyAgent, exec.Model, exec.Effort, c.mode, prompt, p.a.WorkspaceID, "", resumeConv); err != nil {
			return "", err
		}
		return s.SessionID, nil
	case h.Resumed:
		err = n.resumeParked(sctx, c, cwd, prompt)
	case p.to == "codex":
		var s *proto.Session
		if s, err = n.start(sctx, cwd, ps.Launcher, prompt, "", p.a.WorkspaceID, c.mode, "", "", "", "codex", fresh); err != nil {
			return "", err
		}
		return s.SessionID, nil
	default:
		id = newUUID()
		_, err = n.start(sctx, cwd, ps.Launcher, prompt, "", p.a.WorkspaceID, c.mode, ps.Effort, "", id, "claude", fresh)
		if err != nil && !maybeDelivered(err) {
			n.state.setEngineHistory(id, nil)
		}
	}
	if err == nil && p.to == "claude" && n.firstPromptHeldBack(id, began) {
		n.logf("session %s: its first message was held back by a dialog: the handoff waits for the next message", id)
		held := *h
		held.At = began.UTC()
		n.state.update(id, func(v *sessionState) bool { v.PendingHandoff = &held; return true })
	}
	return id, err
}

// firstPromptHeldBack: session id's start, from began on, did not type its first message (a dialog of claude's own
// had the keyboard, held for it or not, the ultracode command may sit in the box: firstPrompt, start).
func (n *Node) firstPromptHeldBack(id string, began time.Time) bool {
	lost, ok := n.lostFirst.get(id)
	return ok && !lost.at.Before(began) && (lost.why == lostDialog || lost.why == lostDialogHeld || lost.why == lostUltracode)
}

// resumeParked resumes the parked session in the switch's pane (ctx: startEngine's) with prompt as its message. The
// switch holds it meanwhile (applyEngineSwitch, switchShare.hold): messages to it and the user's Resume wait. It is
// looked at again first: a resume of it already under way when the hold began (a message resuming a Codex holds its
// typing lock, resumeCodexSession) is waited out, and one that runs again by now, is open in another claude or is no
// Codex thread to resume any more is not resumed here.
func (n *Node) resumeParked(ctx context.Context, c *engineCarry, cwd, prompt string) error {
	p, ps := c.plan, c.ps
	// The start's own first prompt takes it again: only waited out here, within the start's time.
	if err := n.waitTyping(ctx, p.parked); err != nil {
		return fmt.Errorf("a message to session %s is still going in: %w", p.parked, err)
	}
	_ = n.refreshHosts(ctx)
	if a, live := n.agent(p.parked); live {
		return fmt.Errorf("session %s runs again (in %s)", p.parked, a.PaneID)
	}
	prev, had := n.state.get(p.parked)
	var err error
	if p.to == "claude" {
		if err = n.openElsewhereRefusal(p.parked); err == nil {
			resume := p.resume
			resume.EnforceReadonly = c.prev.DispatchReadonly
			var s *proto.Session
			s, err = n.start(ctx, cwd, ps.Launcher, prompt, p.parked, p.a.WorkspaceID, c.mode, ps.Effort, "", "", "claude", resume)
			if err == nil && s.PaneID != p.a.PaneID {
				// it came up somewhere else meanwhile: start found it running and typed nothing
				err = fmt.Errorf("session %s runs in %s", p.parked, s.PaneID)
			}
		}
	} else if _, why := n.codexParked(ctx, p.parked, ps.Launcher); why != "" {
		err = fmt.Errorf("Codex thread %s is not resumed: %s", p.parked, why)
	} else {
		err = n.resumeParkedCodex(ctx, c, prompt)
	}
	if err != nil && !maybeDelivered(err) {
		n.state.putBack(p.parked, prev, had)
	}
	return err
}

// waitTyping waits, within ctx, for whatever holds session id's typing lock (a message going in, a resume of it) to
// let go of it, and lets go of it at once.
func (n *Node) waitTyping(ctx context.Context, id string) error {
	got := make(chan func(), 1)
	go func() { got <- n.execution().Writes().Take(id) }()
	select {
	case unlock := <-got:
		unlock()
		return nil
	case <-ctx.Done():
		go func() { (<-got)() }() // taken later: let go then
		return ctx.Err()
	}
}

func (n *Node) parkedEngine(ctx context.Context, plan *enginePlan, id string, ps proto.PendingSwitch) (cwd, model, why string) {
	pp := &modelswitch.EnginePlan{To: plan.to, Cwd: plan.cwd, Fresh: plan.fresh.Execution}
	return modelswitch.ParkedEngine(ctx, planHost(n), pp, id, ps)
}

// parkedNow says why the parked session of plan is no longer to be resumed by the switch to ps ("" when it is): it
// runs again, or its checks no longer pass (claudeParked, codexParked).
func (n *Node) parkedNow(ctx context.Context, plan *enginePlan, ps proto.PendingSwitch) string {
	pp := &modelswitch.EnginePlan{To: plan.to, Cwd: plan.cwd, Fresh: plan.fresh.Execution, Parked: plan.parked}
	return modelswitch.ParkedNow(ctx, planHost(n), pp, ps)
}

// unconfirmedSwitch ends a switch whose start in the pane may have the user's message (err, delivered "unknown"):
// nothing more is pressed or typed there (another start would run the message twice, a rollback would leave the
// client offering the words again), and the message is answered as not known to have gone. When the session that
// start was for is known (id), the records say the conversation went on in it, as after a switch carried out: it
// carries the history and is the conversation's row. A fresh Codex thread that did not show (prompt: the message it
// was started with) is looked for a while longer (watchLateCodex): the pane no longer stands for the session switched
// away from, and the thread, once it shows, takes the conversation. The pending switch is dropped by the caller.
func (n *Node) unconfirmedSwitch(ctx context.Context, c *engineCarry, id, prompt string, err error) (string, error) {
	p := c.plan
	n.logf("session %s: %s may have the message but did not show it in time (%v): the switch stops here", c.id, engineName(p.to), err)
	switch {
	case id != "":
		n.engineSwitched(ctx, c, id)
	case p.to == "codex":
		n.watchLateCodex(c, prompt)
	}
	return "", uncertain(fmt.Errorf("%s started in the terminal with the message, but did not show in time that it took it: look at the terminal "+
		"before sending the message again (%v)", engineName(p.to), err))
}

// tookUpAgain: session id, which a switch left at left, runs again or has a switch picked for it since: the user took
// it up, and what a late end of that switch writes leaves it as it is.
func (n *Node) tookUpAgain(id string, left time.Time) bool {
	if _, live := n.agent(id); live {
		return modelswitch.TookUpAgain(true, time.Time{}, false, left)
	}
	ps := n.pendingSwitch(id)
	if ps == nil {
		return modelswitch.TookUpAgain(false, time.Time{}, false, left)
	}
	return modelswitch.TookUpAgain(false, ps.At, true, left)
}

// lateCodexWait is how long the node keeps looking for the thread of a fresh Codex a switch did not see come up.
var lateCodexWait = 5 * time.Minute

// watchLateCodex keeps looking, in the background for lateCodexWait at most, for the thread of the fresh Codex a switch
// started with prompt in its pane but did not see come up. Meanwhile the pane is no longer bound to the session
// switched away from (its row would show the Codex, and a message to it be typed into it) and no other thread is
// guessed for it (codexStarting). The thread, once it shows, is bound to the pane and takes the conversation
// (engineSwitched); a pane back at its shell (the Codex exited) ends the look.
func (n *Node) watchLateCodex(c *engineCarry, prompt string) {
	p := c.plan
	pane := p.a.PaneID
	began := c.legs[len(c.legs)-1].Until // before the start: its thread began after it
	n.mu.Lock()
	if n.panes[pane] == c.id {
		delete(n.panes, pane)
	}
	if n.codexStarting == nil {
		n.codexStarting = map[string]bool{}
	}
	n.codexStarting[pane] = true
	n.mu.Unlock()
	// The switch is dropped (applyEngineSwitch), yet a thread may still come: listed as waiting, a row of its own if need be.
	looked := n.switches().looking(proto.Session{SessionID: c.id, Cwd: p.cwd, Launcher: p.own, Agent: p.from, Status: proto.StatusOffline,
		StartedByPersona: c.had, UpdatedAt: time.Now().UTC(), WorkspaceID: p.a.WorkspaceID, SessionPending: &proto.SessionPending{PendingSwitch: new(c.ps)}}, c.legs[len(c.legs)-1].SessionID)
	n.state.update(c.id, func(v *sessionState) bool {
		if v.Pane != pane {
			return false
		}
		v.Pane = ""
		return true
	})
	n.firstWait.Add(1)
	go func() {
		defer n.firstWait.Done()
		defer func() {
			n.mu.Lock()
			delete(n.codexStarting, pane)
			n.mu.Unlock()
			looked()
			n.notifySessions()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), lateCodexWait)
		defer cancel()
		for ctx.Err() == nil && !n.paneAtShell(ctx, pane) {
			id, err := n.waitCodexThread(ctx, pane, p.cwd, prompt, began)
			if err == nil {
				n.bindPane(pane, id)
				n.logf("session %s: Codex thread %s came up late in %s: it takes the conversation", c.id, id, pane)
				n.engineSwitchedTo(ctx, c, id, !n.tookUpAgain(c.id, began))
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}()
}

// resumeParkedCodex resumes the parked Codex thread in the switch's pane (ctx: startEngine's) through the launcher
// picked, with prompt as its message: `<launcher words> resume <id> -- <prompt>` through codex-start, in the thread's
// directory, with the mode, model and effort of the switch. Its record then names that launcher and the history.
func (n *Node) resumeParkedCodex(ctx context.Context, c *engineCarry, prompt string) error {
	p, ps := c.plan, c.ps
	id := p.parked
	if path := n.codexPath(id); path != "" && n.codices != nil && n.codexHeldNow(path) {
		return errors.New("a Codex has the thread open")
	}
	launch, argv, err := n.codexResumeArgv(ctx, ps.Launcher, c.mode, p.parkedCwd, p.resume)
	if err != nil {
		return err
	}
	prev, had := n.state.get(id)
	argv = codexTaskArgs(argv, codexKeptTaskInstructions(prev))
	if had {
		n.state.setEngineHistory(id, c.legs) // before it shows in the pane: one row for the conversation from then on
	}
	err = n.resumeCodex(ctx, launch, id, sessionState{Cwd: p.parkedCwd, Launcher: ps.Launcher, AppMode: c.mode}, argv, prompt, p.a.WorkspaceID, "")
	if err != nil {
		if maybeDelivered(err) {
			codexResumes.Store(id, time.Now()) // it may still come up in the pane: no second writer of the thread
		}
		return err
	}
	codexResumes.Delete(id)
	st := sessionState{Pane: p.a.PaneID, Launcher: ps.Launcher, Cwd: p.parkedCwd, StartedAt: time.Now().UTC(), Model: p.resume.Model,
		ModelEffort: p.resume.Effort, EngineHistory: c.legs, DispatchReadonly: c.prev.DispatchReadonly || prev.DispatchReadonly, TaskInstructions: prev.TaskInstructions, TaskInstructionChannel: prev.TaskInstructionChannel}
	if had && !prev.StartedAt.IsZero() {
		st.StartedAt = prev.StartedAt
	}
	if c.mode == proto.ModePlan || c.mode == proto.ModeBypass {
		st.AppMode = c.mode
	}
	n.state.put(id, st)
	return nil
}

// comeBack resumes session id on its own launcher in the switch's pane after the other engine did not come up, with
// no message (it is refused, its words kept): a Claude Code agent as #5035 brings it back (the model it last switched
// to, its modes; the record put back as it was), a Codex one with `codex resume <id>` through its launcher with its
// record's model, effort and mode.
func (n *Node) comeBack(ctx context.Context, c *engineCarry, shells []string, dir string) error {
	p := c.plan
	sctx, cancel := switchStartCtx(ctx, p.a, p.h, p.ref, shells, dir, p.cwd)
	defer cancel()
	if p.from == "claude" {
		n.state.restoreLaunch(c.id, c.prev, c.had, p.own)
		_, err := n.start(sctx, p.cwd, p.own, "", c.id, p.a.WorkspaceID, c.backMode, c.backEffort, "", "", "claude", c.back)
		n.state.restoreLaunch(c.id, c.prev, c.had, p.own) // the start wrote a new record, whether it came up or not
		return err
	}
	if p.from == agyAgent {
		launch, err := n.launcherFor(n.startKind(sctx))
		if err != nil {
			return err
		}
		_, err = n.startWorkAgentWithResume(sctx, launch, p.cwd, p.own, agyAgent, c.prev.Model, c.prev.ModelEffort, c.prev.AppMode, "", p.a.WorkspaceID, "", c.agyConv)
		n.state.restoreLaunch(c.id, c.prev, c.had, p.own)
		return err
	}
	launch, argv, err := n.codexResumeArgv(sctx, p.own, c.prev.AppMode, p.cwd, modelExecution{Model: c.prev.Model, Effort: c.prev.ModelEffort})
	if err != nil {
		return err
	}
	return n.resumeCodex(sctx, launch, c.id, sessionState{Cwd: p.cwd, Launcher: p.own, AppMode: c.prev.AppMode}, codexTaskArgs(argv, codexKeptTaskInstructions(c.prev)), "", p.a.WorkspaceID, "")
}

// codexResumeArgv is the host a resume of a Codex thread starts on (ctx's) and the words it runs through launcher
// (resumeCodex adds `resume <id>`): in permission mode mode (plan read-only, bypassPermissions without approvals or
// sandbox) with model execution e, less an effort Codex's config already runs in cwd (codexOwnEffort).
func (n *Node) codexResumeArgv(ctx context.Context, launcher, mode, cwd string, e modelExecution) (host.Launcher, []string, error) {
	launch, err := n.launcherFor(n.startKind(ctx))
	if err != nil {
		return nil, nil, err
	}
	argv, ok := n.codexLauncher(ctx, launcher)
	if !ok {
		return nil, nil, fmt.Errorf("launcher %s does not run Codex", launcher)
	}
	if argv, err = n.codexReadonlyArgs(launcher, argv, mode); err != nil {
		return nil, nil, err
	}
	e = n.codexOwnEffort(ctx, argv, codexPaneEnv(launch), cwd, e)
	if mode == proto.ModeBypass {
		argv = n.codexBypassArgv(launcher, argv)
	}
	return launch, codexExecutionArgs(argv, e), nil
}

// forgetCodexJoin: Persona no longer joins Codex thread id again when its app-server comes back (config.Joined), once
// the conversation has moved on from it to Claude Code (engine_switch.go). The join of the running connection stays
// until that connection ends: the list leaves the thread out meanwhile (parkedRow).
func (n *Node) forgetCodexJoin(id string) {
	r := n.codices
	if r == nil {
		return
	}
	r.mu.Lock()
	_, joined := r.config.Joined[id]
	delete(r.config.Joined, id)
	r.mu.Unlock()
	if joined {
		n.rememberCodex()
	}
}

// engineSwitched writes what a switch carried out leaves: the new session newID carries the conversation's history and
// no switch (a record made for it when it has none), the model picked shown until a reply names one; session id, now
// an earlier stretch of it, has neither history nor switch nor pane, and a Codex one is not joined again on its
// app-server; the pane, when Persona opened it for id, is marked as the new session's terminal.
func (n *Node) engineSwitched(ctx context.Context, c *engineCarry, newID string) {
	n.engineSwitchedTo(ctx, c, newID, true)
}

// engineSwitchedTo is engineSwitched; old false leaves the session switched away from as it is (a late Codex thread
// found after the user took that session up again, watchLateCodex).
func (n *Node) engineSwitchedTo(ctx context.Context, c *engineCarry, newID string, old bool) {
	p := c.plan
	recorded := n.state.update(newID, func(v *sessionState) bool {
		v.EngineHistory, v.PendingSwitch, v.DispatchReadonly = slices.Clone(c.legs), nil, v.DispatchReadonly || c.prev.DispatchReadonly
		if p.to == "codex" && c.ps.Model != "" && v.Model == "" {
			v.Model = c.ps.Model // what a Resume of it runs (resumeOtherWith)
		}
		if p.to == "codex" && v.ModelEffort == "" {
			v.ModelEffort = p.fresh.Effort
		}
		return true
	})
	if !recorded {
		// A session Persona has no record of (a parked Codex thread started elsewhere, a late thread): one now, or the
		// conversation's chain would end at the session switched away from and both be rows.
		st := sessionState{Pane: p.a.PaneID, Launcher: c.ps.Launcher, Cwd: p.cwd, StartedAt: time.Now().UTC(), EngineHistory: slices.Clone(c.legs), DispatchReadonly: c.prev.DispatchReadonly}
		if newID == p.parked {
			st.Cwd = p.parkedCwd
		}
		if p.to == "codex" {
			st.Model, st.ModelEffort = c.ps.Model, p.fresh.Effort
			if c.mode == proto.ModePlan || c.mode == proto.ModeBypass {
				st.AppMode = c.mode
			}
		}
		n.state.put(newID, st)
	}
	if newID != c.id && old {
		n.state.update(c.id, func(v *sessionState) bool {
			v.EngineHistory, v.PendingSwitch, v.PendingHandoff = nil, nil, nil
			if v.Pane == p.a.PaneID {
				v.Pane = "" // the pane is the new session's: a reload binds it to that one only
			}
			return true
		})
	}
	if old {
		n.switches().setPending(c.id, nil)
		if p.from == "codex" {
			n.forgetCodexJoin(c.id)
		}
		if p.from == agyAgent && c.agyConv != "" {
			legID := agyAgent + "-" + c.agyConv
			if _, exists := n.state.get(legID); !exists {
				n.state.put(legID, sessionState{
					Launcher:    p.own,
					Cwd:         p.cwd,
					Model:       c.prev.Model,
					ModelEffort: c.prev.ModelEffort,
					AppMode:     c.prev.AppMode,
					StartedAt:   c.prev.StartedAt,
				})
			}
		}
	}
	if p.to == "claude" {
		n.noteSwitchedModel(newID, c.ps)
	}
	n.mu.Lock()
	mark := n.personaTabLocked(p.a)
	n.mu.Unlock()
	if mark == c.id {
		if launch, ok := p.h.(host.Launcher); ok {
			n.markPersonaTab(ctx, launch, p.ref, newID)
		}
	}
	n.notifySessions()
}

// pendingHandoff is a handoff of a switch to the other engine (sessionState.PendingHandoff when it waits for the next
// message): its text, the engines, the model it names and whether the session was resumed (handoffMessage).
type pendingHandoff struct {
	Text    string `json:"text"`
	From    string `json:"from"`
	To      string `json:"to"`
	Model   string `json:"model,omitempty"`
	Resumed bool   `json:"resumed,omitempty"`
	// At is when the start that held its first message back began: a message the session got since (typed at the
	// computer, or one sent before whose arrival was not confirmed) went without it, or with it, and the handoff is
	// dropped then rather than put in front again (send.go).
	At time.Time `json:"at"`
}

// dropHandoff clears session id's pending handoff (h: only that one; nil: any).
func (n *Node) dropHandoff(id string, h *pendingHandoff) {
	n.state.update(id, func(v *sessionState) bool {
		if v.PendingHandoff == nil || h != nil && v.PendingHandoff != h {
			return false
		}
		v.PendingHandoff = nil
		return true
	})
}

// message is the handoff's block with message after it.
func (h *pendingHandoff) message(message string) string {
	return handoffMessage(h.Text, h.From, h.To, h.Model, h.Resumed, message)
}

// codexMessageMayHaveGone says, after a Codex start or resume in a switch's pane did not answer with its thread,
// whether the message may be in that Codex all the same. Not when codex-start never claimed its file, which is
// withdrawn here (renamed away first: codex-start claims it by a rename too, so exactly one of them has it, and a
// shell that runs the typed line later finds nothing), nor when the pane shows only its shell again (codex-start
// failed, or the Codex exited, and no thread of it began with the message). Otherwise (a Codex runs in the pane, or
// what runs there cannot be told) it may: what codex-start printed is not read, since a note of it is followed by the
// Codex with the message.
func (n *Node) codexMessageMayHaveGone(ctx context.Context, pane, file string) bool {
	if os.Rename(file, file+".withdrawn") == nil {
		_ = os.Remove(file + ".withdrawn")
		return false
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if n.paneAtShell(cctx, pane) {
		return false
	}
	// A line saying codex-start could not run the launcher: the shell it fails back to may not be in front yet.
	if sc, err := n.readPane(cctx, pane, "visible", 30); err == nil && strings.Contains(sc, codexStartError) {
		for deadline := time.Now().Add(codexFailWait); time.Now().Before(deadline); {
			time.Sleep(200 * time.Millisecond)
			if n.paneAtShell(cctx, pane) {
				return false
			}
		}
	}
	return true
}

// codexFailWait is how long a pane showing codex-start's failure has for its shell to come back in front.
const codexFailWait = 3 * time.Second

// paneAtShell: only shells run in front of pane, as its host says (false when it cannot say).
func (n *Node) paneAtShell(ctx context.Context, pane string) bool {
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return false
	}
	f, ok := h.(host.ForegroundNamer)
	if !ok {
		return false
	}
	names, err := f.PaneForeground(ctx, ref)
	return err == nil && len(names) > 0 && allShells(names)
}

// carryTodo hands the to-do the agent in pane ref works on to whatever starts there next, best effort: the pane's
// persona_todo_ref written as its persona_from, as a dispatcher marks a child Agent (docs/assistant/todos.md
// "Following spawned Agents"), so the new session joins the same to-do.
func (n *Node) carryTodo(ctx context.Context, h host.Host, ref host.PaneRef, a host.Agent) {
	todo := a.Tokens["persona_todo_ref"]
	if todo == "" {
		return
	}
	if r, ok := h.(host.MetadataReporter); ok {
		if err := r.ReportMetadata(ctx, ref, "persona", map[string]*string{"persona_from": &todo}); err != nil {
			n.logf("pane %s: could not hand its to-do on: %v", a.PaneID, err)
		}
	}
}

// codexHolds: a Codex CLI process (not an app-server, which keeps a thread it has loaded) has the rollout at path
// open. Processes that cannot be read count as not holding it: the agent has left its pane, and nothing of the other
// engine writes the rollout.
func (n *Node) codexHolds(path string) bool {
	if path == "" || n.codices == nil {
		return false
	}
	open, _ := n.codexOpenNow(path, true)
	return open
}

// stretchGrace is how long after the conversation left a session that session's own last activity still counts as the
// switch's (the agent quitting writes its transcript a moment after the first Ctrl+C).
const stretchGrace = 2 * time.Minute

// --- modelswitch compatibility aliases ---
// Compact compatibility aliases for the engine/launcher rule core sunk into
// agentexec/modelswitch. The node root keeps the shell/process helpers and the
// Node orchestration; these names preserve every existing call site and the
// white-box test surface without copying the implementations back.
var (
	isSwitchEngine    = modelswitch.IsSwitchEngine
	agentEngine       = modelswitch.AgentEngine
	engineUnsupported = modelswitch.EngineUnsupported
	validEngineEffort = modelswitch.ValidEngineEffort
	switchUnsupported = modelswitch.SwitchUnsupported
	switchUnderWay    = modelswitch.SwitchUnderWay
	asSwitchError     = modelswitch.AsSwitchError
	absConfigDir      = modelswitch.AbsConfigDir
	parkedRow         = modelswitch.ParkedRow
	joinStretches     = modelswitch.JoinStretches
	engineName        = modelswitch.EngineName
	handoffSpans      = modelswitch.HandoffSpans
	engineHistoryOf   = modelswitch.EngineHistoryOf
	cdFirst           = modelswitch.CdFirst
)

func unconfirmedStart(err error) error {
	return modelswitch.UnconfirmedStart(err, deliveredUnknown)
}

func withEngineHistory(ctx context.Context, legs []proto.EngineLeg) context.Context {
	return modelswitch.WithEngineHistory(ctx, legs)
}

func withCdFirst(ctx context.Context) context.Context { return modelswitch.WithCdFirst(ctx) }

// cdThen keeps the root-owned PowerShell/OS shell quoting.
func cdThen(dir, cmd string, shells ...string) string {
	if powerShellPane(shells...) {
		return "Set-Location -LiteralPath " + powerShellQuote(dir) + "; " + cmd
	}
	sep := " && "
	for _, sh := range shells {
		switch strings.TrimPrefix(filepath.Base(sh), "-") {
		case "nu", "elvish":
			sep = "; "
		}
	}
	return "cd " + shellQuote(dir) + sep + cmd
}

// --- PlanHost adapter ---
// planHostAdapter binds *Node to the modelswitch.PlanHost port. It is the only
// place the leaf's snapshot DTOs are converted from root-only records.
type planHostAdapter struct{ n *Node }

func (a *planHostAdapter) Session(id string) (modelswitch.SessionView, bool) {
	st, ok := a.n.state.get(id)
	if !ok {
		return modelswitch.SessionView{}, false
	}
	return modelswitch.SessionView{
		Launcher:      st.Launcher,
		Cwd:           st.Cwd,
		Model:         st.Model,
		ModelSource:   st.ModelSource,
		PlanThen:      st.PlanThen,
		EngineHistory: st.EngineHistory,
	}, true
}

func (a *planHostAdapter) OwnLauncher(id string) (string, bool) { return a.n.ownLauncher(id) }
func (a *planHostAdapter) Agent(id string) (host.Agent, bool)   { return a.n.agent(id) }
func (a *planHostAdapter) SwitchSession(ctx context.Context, id string, engine bool) (host.Agent, host.Host, host.PaneRef, error) {
	return a.n.switchSession(ctx, id, engine)
}
func (a *planHostAdapter) TranscriptPath(id string) string { return a.n.transcriptPath(id) }
func (a *planHostAdapter) TranscriptCwd(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return a.n.meta(path, st).cwd
}

func (a *planHostAdapter) AgentKindOf(name, given string) string { return a.n.agentKindOf(name, given) }
func (a *planHostAdapter) Launchers(ctx context.Context, refresh ...bool) ([]proto.Launcher, error) {
	return a.n.launchers(ctx, refresh...)
}
func (a *planHostAdapter) EnsureManaged(ctx context.Context, name string) error {
	return a.n.ensureManaged(ctx, name)
}
func (a *planHostAdapter) KnownLauncher(ctx context.Context, name string) bool {
	return a.n.knownLauncher(ctx, name)
}
func (a *planHostAdapter) RuntimeEngineID(name string) string {
	h, _ := a.n.startRuntime(name)
	if h == nil {
		return ""
	}
	return h.id()
}
func (a *planHostAdapter) LauncherModelsAgent(ctx context.Context, name, agentType string) string {
	return a.n.launcherModelsAgent(ctx, name, agentType)
}
func (a *planHostAdapter) LauncherRemoteAgent(name string) bool { return a.n.launcherRemoteAgent(name) }
func (a *planHostAdapter) ResolveFamily(ctx context.Context, launcher string) (string, error) {
	plan, err := a.n.resolveInteractivePlan(ctx, launcher)
	if err != nil {
		return "", err
	}
	return string(plan.Adapter.Family), nil
}
func (a *planHostAdapter) ManagedLauncher(name string) (proto.ManagedLauncher, bool) {
	return a.n.managedLauncher(name)
}
func (a *planHostAdapter) CachedLauncherModel(name string) string {
	if l, ok := a.n.managedLauncher(name); ok {
		return l.Model
	}
	launcherCache.Lock()
	defer launcherCache.Unlock()
	for _, l := range launcherCache.list {
		if l.Name == name {
			return l.Model
		}
	}
	return ""
}
func (a *planHostAdapter) LauncherProbeView(ctx context.Context, name string) (modelswitch.ProbeView, error) {
	p, err := a.n.launcherProbe(ctx, name)
	if err != nil {
		return modelswitch.ProbeView{}, err
	}
	return modelswitch.ProbeView{Agent: p.Agent, Args: p.Args, Env: p.Env, Shell: p.Shell, Unset: p.Unset}, nil
}
func (a *planHostAdapter) LauncherClaudeDir(ctx context.Context, launcher string) (string, bool) {
	return a.n.launcherClaudeDir(ctx, launcher)
}
func (a *planHostAdapter) SwitchModel(launcher, cwd, dir string, known bool) (string, bool) {
	return a.n.switchModel(launcher, cwd, dir, known)
}
func (a *planHostAdapter) CheckSwitchConfigDir(id, launcher, dir string, known bool) error {
	return a.n.checkSwitchConfigDir(id, launcher, dir, known)
}

func (a *planHostAdapter) CodexLauncher(ctx context.Context, launcher string) ([]string, bool) {
	return a.n.codexLauncher(ctx, launcher)
}
func (a *planHostAdapter) CodexFunctionLauncher(ctx context.Context, launcher string, probe bool) error {
	return a.n.codexFunctionLauncher(ctx, launcher, probe)
}
func (a *planHostAdapter) LauncherModelCheck(ctx context.Context, name, model string) (string, error) {
	return a.n.launcherModelCheck(ctx, name, model)
}
func (a *planHostAdapter) CodexCwd(id string) string { return a.n.codexCwd(id) }
func (a *planHostAdapter) CodexResumable(ctx context.Context, id string) bool {
	return a.n.codexResumable(ctx, id)
}
func (a *planHostAdapter) CodexResumeLauncher(ctx context.Context, launcher string) string {
	return a.n.codexResumeLauncher(ctx, launcher)
}

func (a *planHostAdapter) AgyRootFor(conversation string) string { return a.n.agyRootFor(conversation) }
func (a *planHostAdapter) AgyPresence(dir, conversation string) (gone, held bool) {
	root, err := agyBrain(dir, conversation)
	if err != nil {
		return true, false
	}
	root.Close()
	a.n.mu.Lock()
	claimed := a.n.agyConversationClaimedElsewhereLocked("", conversation)
	a.n.mu.Unlock()
	return false, claimed || agyPresenceHeld(dir, conversation)
}
func (a *planHostAdapter) AgyPaneStartModel(ctx context.Context, launcher, model, effort string) (string, error) {
	return a.n.agyPaneStartModel(ctx, launcher, model, effort)
}
func (a *planHostAdapter) CodexResumeRecent(id string) bool {
	at, ok := codexResumes.Load(id)
	if !ok {
		return false
	}
	return time.Since(at.(time.Time)) < codexResumeHold
}

func (a *planHostAdapter) BusyView(ctx context.Context, id string, now time.Time) modelswitch.BusyView {
	_ = a.n.refreshHosts(ctx)
	ag, ok := a.n.agent(id)
	v := modelswitch.BusyView{Agent: ag, AgentStatus: ag.AgentStatus, Live: ok}
	if !ok {
		return v
	}
	v.WorkSent = a.n.workSent.recent(ag.PaneID, now)
	if r := a.n.starts.get(id); r != nil && r.ended.IsZero() {
		v.Starting = true
	}
	v.InFlight = a.n.switches().inFlight(id)
	if _, t, err := a.n.codexOwner(id); err == nil {
		v.CodexTurn = t.turn
		v.CodexTurnOK = true
	}
	v.CodexTurnOver = a.n.codexTurnOver(id, now)
	return v
}
func (a *planHostAdapter) SwitchBusy(ctx context.Context, id string) string {
	return a.n.switchBusy(ctx, id)
}
func (a *planHostAdapter) RefreshHosts(ctx context.Context) error { return a.n.refreshHosts(ctx) }
func (a *planHostAdapter) OpenElsewhereRefusal(id string) error {
	return a.n.openElsewhereRefusal(id)
}
func (a *planHostAdapter) PlanThenSafe(id string) string   { return a.n.planThen(id) }
func (a *planHostAdapter) OffLauncherSafe(id string) bool  { return a.n.offLauncher(id) }
func (a *planHostAdapter) Logf(format string, args ...any) { a.n.logf(format, args...) }

// planHost binds the Node to the leaf planning port.
func planHost(n *Node) modelswitch.PlanHost { return &planHostAdapter{n: n} }

func (a *planHostAdapter) RuntimeAssistant(id string) bool { return a.n.runtimeAssistant(id) }
func (a *planHostAdapter) RuntimeRoute(route proto.SessionRouteRef) (string, string, bool) {
	h, targetID, ok := a.n.runtimeForRoute(route)
	if !ok {
		return "", "", false
	}
	launcher := ""
	if h != nil {
		if row, exists := h.row(targetID); exists {
			launcher = row.Launcher
		}
	}
	return targetID, launcher, true
}
func (a *planHostAdapter) RuntimeBelongs(id string) bool {
	_, _, known := a.n.runtimes.belongs(id)
	return known
}
