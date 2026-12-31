package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/proto"
)

// Codex's own part of a switch to or from another CLI (sessionexec/switchflow): what leaving, coming back and resuming a
// thread in the switch's pane take.

func (c codexCLI) Own(id string) (string, bool) { return c.recorded(id, "codex") }

func (c codexCLI) Left(m *switchflow.Move) { c.n.forgetCodexJoin(m.ID()) }

func (c codexCLI) VerifyOwn(ctx context.Context, own string) error {
	if _, ok := c.n.codexLauncher(ctx, own); !ok {
		return fmt.Errorf("its launcher %s no longer runs Codex, so it could not be brought back on it", own)
	}
	return nil
}

func (c codexCLI) Busy(ctx context.Context, id string) string {
	a, live, starting := c.n.terminalNow(ctx, id)
	if !live {
		return ""
	}
	_, t, err := c.n.codexOwner(id)
	return modelswitch.CodexBusy(a.AgentStatus, c.n.codexTurnOverIn(id, time.Now(), nil), err == nil && t.turn != "", starting)
}

func (c codexCLI) StillOpen(id string) error {
	if c.n.codexHolds(c.n.codexPath(id)) {
		return errors.New("a Codex still has the thread open")
	}
	return nil
}

// ComeBack resumes the thread through its own launcher with its record's model, effort and mode.
func (c codexCLI) ComeBack(ctx context.Context, m *switchflow.Move) error {
	prev, own, cwd := m.Before(), m.Own(), m.Folder()
	launch, argv, err := c.n.codexResumeArgv(ctx, own, prev.AppMode(), cwd, modelExecution{Execution: modelswitch.Execution{Model: prev.Model(), Effort: prev.ModelEffort()}})
	if err != nil {
		return err
	}
	return c.n.resumeCodex(ctx, launch, m.ID(), codexResume{cwd: cwd, launcher: own, mode: prev.AppMode()},
		codexTaskArgs(argv, codexKeptTaskInstructions(prev)), "", m.Site().Agent().WorkspaceID, "")
}

func (codexCLI) CheckEffort(effort string) error {
	return modelswitch.ValidEngineEffort("codex", effort)
}

func (c codexCLI) CheckLauncher(ctx context.Context, launcher, model string) error {
	if err := c.n.launcherRuns(ctx, launcher, "codex"); err != nil {
		return err
	}
	if _, ok := c.n.codexLauncher(ctx, launcher); !ok {
		if err := c.n.codexFunctionLauncher(ctx, launcher, true); err != nil {
			return switchflow.EngineUnsupported(err.Error())
		}
		return refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s does not run Codex", launcher), nil)
	}
	return c.n.launcherTakes(ctx, launcher, model)
}

func (codexCLI) Fresh(_ context.Context, ps proto.PendingSwitch) (model, effort string, err error) {
	return ps.Model, modelswitch.PickedEffort(ps.Effort), nil
}

// Parked: nothing may have a Codex thread open (codexResumableIn), and the launcher must run Codex in the home the
// thread is in (codexResumeLauncher).
func (c codexCLI) Parked(ctx context.Context, p *switchflow.Plan, id string) (cwd, model, why string) {
	at, resumed := codexResumes.Load(id)
	switch {
	case !c.n.codexResumableIn(ctx, id, nil):
		return "", p.Model(), "something has it open, or it is not a terminal Codex thread"
	case c.n.codexResumeLauncher(ctx, p.Launcher()) != p.Launcher():
		return "", p.Model(), "launcher " + p.Launcher() + " runs Codex in another home"
	case resumed && time.Since(at.(time.Time)) < codexResumeHold:
		return "", p.Model(), "a resume of it may still be coming up"
	}
	cwd, why = modelswitch.ParkedFolder(c.Folder(id, host.Agent{}))
	return cwd, p.Model(), why
}

func (c codexCLI) StartLeg(ctx context.Context, m *switchflow.Move, h *recordwire.Handoff, cwd, prompt string) (string, error) {
	if h.Resumed {
		return m.Parked(), c.resumeLeg(ctx, m, prompt)
	}
	s, err := c.n.start(ctx, cwd, m.Pick().Launcher, prompt, "", m.Site().Agent().WorkspaceID, m.Mode(), "", "", "", "codex", freshExecution(m))
	if err != nil {
		return "", err
	}
	return s.SessionID, nil
}

// resumeLeg resumes the parked Codex thread through the launcher picked, with prompt as its message: `<launcher words> resume <id> -- <prompt>` through codex-start, in the thread's directory, with the mode,
// model and effort of the switch. Its record then names that launcher and the history.
func (c codexCLI) resumeLeg(ctx context.Context, m *switchflow.Move, prompt string) error {
	n, ps, id, cwd, a := c.n, m.Pick(), m.Parked(), m.ParkedFolder(), m.Site().Agent()
	if path := n.codexPath(id); path != "" && n.codices != nil && n.codexHeldNow(path) {
		return errors.New("a Codex has the thread open")
	}
	e := modelExecution{Execution: modelswitch.Execution{Model: m.ResumeModel(), Effort: m.Effort()}}
	launch, argv, err := n.codexResumeArgv(ctx, ps.Launcher, m.Mode(), cwd, e)
	if err != nil {
		return err
	}
	prev, had := n.state.Get(id)
	argv = codexTaskArgs(argv, codexKeptTaskInstructions(prev))
	if had {
		n.state.TransferEngineHistory(id, m.Legs()) // before it shows in the pane: one row for the conversation from then on
	}
	err = n.resumeCodex(ctx, launch, id, codexResume{cwd: cwd, launcher: ps.Launcher, mode: m.Mode()}, argv, prompt, a.WorkspaceID, "")
	if err != nil {
		if maybeDelivered(err) {
			codexResumes.Store(id, time.Now()) // it may still come up in the pane: no second writer of the thread
		}
		return err
	}
	codexResumes.Delete(id)
	n.state.RecordSwitchStart(id, recordwire.SwitchStart{Pane: a.PaneID, Launcher: ps.Launcher, Cwd: cwd, Model: e.Model, Effort: e.Effort,
		Mode: m.Mode(), Legs: m.Legs(), Readonly: m.Before().DispatchReadonly() || prev.DispatchReadonly(), StartedAt: prev.StartedAt(),
		Instructions: prev.TaskInstructions(), InstructionChannel: prev.TaskInstructionChannel()})
	return nil
}

// lateCodexWait is how long the node keeps looking for the thread of a fresh Codex a switch did not see come up.
var lateCodexWait = 5 * time.Minute

// Unseen keeps looking, in the background for lateCodexWait at most, for the thread of the fresh Codex a switch started
// with prompt in its pane but did not see come up. Meanwhile the pane is no longer bound to the session switched away
// from (its row would show the Codex, and a message to it be typed into it) and no other thread is guessed for it
// (ReleaseForStart).
func (c codexCLI) Unseen(m *switchflow.Move, prompt string) {
	n, pane := c.n, m.Site().Agent().PaneID
	opening := n.panes.ReleaseForStart(n.paneGrants(), pane, m.ID())
	look := n.switching().Late(m, lateCodexWait, func(ctx context.Context) string {
		id, err := n.waitCodexThread(ctx, pane, m.Folder(), prompt, m.Began())
		if err != nil {
			return ""
		}
		n.bindPaneSeen(pane, id, time.Now)
		return id
	})
	n.firstWait.Add(1)
	go func() {
		defer n.firstWait.Done()
		defer n.panes.EndStarting(opening)
		look()
	}()
}

func (codexCLI) RecordedAs(m *switchflow.Move) (model, effort, mode string) {
	return m.Pick().Model, m.Effort(), m.Mode()
}

// Folder is the directory Codex session id runs in: its record's, else the one its rollout's session_meta names.
func (c codexCLI) Folder(id string, _ host.Agent) string {
	n := c.n
	if st, ok := n.state.Get(id); ok && st.Cwd() != "" {
		return st.Cwd()
	}
	if src, ok := n.codexSource(id); ok && src.path != "" {
		return metaOf(src.home, src.path).cwd
	}
	if p := n.codexPath(id); p != "" {
		return metaOf(n.codexHome(), p).cwd
	}
	return ""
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
// the conversation has moved on from it to Claude Code (sessionexec/switchflow/move.go). The join of the running connection stays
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
	return switchflow.NewSite(host.Agent{PaneID: pane}, h, ref).AtShell(ctx)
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
