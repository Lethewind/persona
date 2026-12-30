package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
)

// Starting a session in Claude's desktop app (docs/integrations/claude-integration.md
// "New sessions in the desktop app", #5480): the launcher/terminal routing and the
// four steps (CLI seed -> mode stamp -> app import -> first message). What the app
// takes, where a session runs and the wait for its import are
// node/agentexec/claude/desktop's (startflow.go).

// claudeDesktopLauncher is the launcher a computer whose desktop app keeps Claude
// Code sessions offers (launchers.list).
const claudeDesktopLauncher = desktop.DesktopLauncherName

var (
	// desktopSeedWait bounds the CLI writing the session; desktopImportWait the app importing it; desktopFirstSendWait
	// the first message being delivered before the start is acknowledged. White-box tests shorten these.
	desktopSeedWait      = 30 * time.Second
	desktopImportWait    = 15 * time.Second
	desktopFirstSendWait = 2 * time.Minute

	// seedDesktopSession writes session id in dir with the CLI at claude, named title (a variable: tests write their own).
	seedDesktopSession = func(ctx context.Context, claude, dir, id, title string) error {
		ctx, cancel := context.WithTimeout(ctx, desktopSeedWait)
		defer cancel()
		program, prefix, err := desktopClaudeProgram(claude)
		if err != nil {
			return err
		}
		argv := desktop.SeedArgv(prefix, id, title)
		cmd := exec.CommandContext(ctx, program, argv...)
		cmd.Dir = dir
		cmd.Env = desktopSeedEnv(os.Environ())
		prepareDesktopChild(cmd)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v: %s", err, strings.TrimSpace(lastLines(string(out), 3)))
		}
		return nil
	}
)

// desktopSeedEnv is env without what makes a claude another's: a running Claude Code's variables and the assistant's
// (agentenv.go), and a config directory of its own, so the transcript is where the app looks (~/.claude).
func desktopSeedEnv(env []string) []string {
	return desktop.SeedEnv(env, assistantOnlyEnvNames())
}

// desktopKeepsSessions: the desktop app on this computer keeps Claude Code sessions (its index directory is there), so
// it can take one. desktop.DefaultDirs knows the native platform's data directories.
func (n *Node) desktopKeepsSessions() bool {
	return desktop.DesktopNewKeepsSessions(claudeDesktopOpens, desktop.DefaultDirs(n.home))
}

// withDesktopLauncher is list with the desktop app's launcher after it, on a computer whose app keeps sessions and
// where the CLI that writes them is found; added reports whether it was. A launcher of the login shell's with its
// name is left as it is: that one runs.
func (n *Node) withDesktopLauncher(list []proto.Launcher) (out []proto.Launcher, added bool) {
	if n.sessionScope != nil || !n.desktopKeepsSessions() || slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == claudeDesktopLauncher }) {
		return list, false
	}
	if _, err := desktop.DesktopModelsExecutable(n.home, desktopExecPort{}); err != nil {
		return list, false
	}
	return desktop.DesktopNewWithLauncher(list, true, true, false)
}

// isDesktopLauncher: name is the desktop app's launcher, not a login shell's of that name. The classification core
// lives in the desktop package; the node supplies its live shell-launcher set.
func isDesktopLauncher(name string) bool {
	return desktop.IsLauncher(name, shellLauncherNames())
}

// errDesktopLauncherInTerminal refuses the desktop app's launcher where a terminal would run it; errCodexAppLauncherInTerminal
// the Codex App's (codexapp_new.go).
var (
	errDesktopLauncherInTerminal  = errors.New("claude-desktop 只在 Claude 桌面版里新开会话，不能在终端里运行；换一个启动器。")
	errCodexAppLauncherInTerminal = errors.New("codex-app 只在 Codex App 里新开对话，不能在终端里运行；换一个启动器。")
)

// terminalLauncher is the launcher a start in a terminal runs (control.go start): an app's (the desktop app's, the Codex
// App's) runs nowhere but in its app. A resume naming one (New Agent's launcher, which the hub sends for a session
// nothing says the launcher of) runs plain claude or codex; a new start with one is refused (session.start sends it to
// its app before this; Run Agent Here and a work session would type it into a shell).
func terminalLauncher(launcher, resume string) (string, error) {
	if command, refuseNew, handled := desktop.TerminalLauncher(launcher, resume, shellLauncherNames()); handled {
		if refuseNew {
			return "", errDesktopLauncherInTerminal
		}
		return command, nil
	}
	switch {
	case isCodexAppLauncher(launcher) && resume == "":
		return "", errCodexAppLauncherInTerminal
	case isCodexAppLauncher(launcher):
		return "codex", nil
	}
	return launcher, nil
}

// startInDesktopApp starts a new session in the desktop app for a start with its launcher; handled false for any
// other start. A resume only retries setup of an existing desktop session, without creating a second transcript.
func (n *Node) startInDesktopApp(ctx context.Context, p runtimeStartParams) (s *proto.Session, err error, handled bool) {
	if !isDesktopLauncher(p.Launcher) {
		return nil, nil, false
	}
	if p.Resume != "" {
		s, err = n.resumeDesktopSession(ctx, p)
	} else {
		s, err = n.newDesktopSession(ctx, p)
	}
	return s, err, true
}

// desktopSettings checks the model and effort a start asks for.
func desktopSettings(p runtimeStartParams) (model string, err error) {
	model = strings.TrimSpace(p.Model)
	if model != "" && !proto.ValidModelID(model) {
		return "", fmt.Errorf("invalid model %q", p.Model)
	}
	return model, validModes("", p.Effort)
}

// newDesktopSession creates a session in the app. Once its transcript is there the session is returned with the error
// of any later step, so that a retry goes on with it (sessionexec.DesktopCreatedError).
func (n *Node) newDesktopSession(ctx context.Context, p runtimeStartParams) (*proto.Session, error) {
	if n.sessionScope != nil {
		return nil, desktop.OutOfScope("Desktop sessions are unavailable in a scoped node.")
	}
	if err := desktop.CheckProject(p.DesktopProjectID, p.Cwd, n.home); err != nil {
		return nil, err
	}
	if !n.desktopKeepsSessions() {
		return nil, desktop.ErrNoSessions
	}
	if p.PermissionMode == proto.ModePlan && !n.desktopPlanReady("") {
		return nil, readonlyStartUnsupported()
	}
	if strings.HasPrefix(strings.TrimSpace(p.Prompt), "/") {
		return nil, desktop.NoCommands() // the first message goes to the inbox
	}
	model, err := desktopSettings(p)
	if err != nil {
		return nil, err
	}
	claude, err := desktop.SeedCLI(n.home, desktopExecPort{})
	if err != nil {
		return nil, err
	}
	dir, err := n.desktopStartDir(p.Cwd)
	if err != nil {
		return nil, err
	}
	id := newUUID()
	s := desktop.NewSession(id, dir, filepath.Base(dir), model, p.Effort, time.Now())
	s.StartedByPersona, s.Capabilities = true, claudeDesktopCapabilities(claudeDesktopOpens)
	launch := localws.LaunchFrom(ctx)
	if launch != nil {
		if err := launch.BeforeDispatch(id); err != nil {
			return nil, err
		}
	}
	seedErr := seedDesktopSession(ctx, claude, dir, id, s.Title)
	path := n.transcriptPath(id)
	if seedErr != nil && path == "" {
		return nil, desktop.NotSeeded(seedErr)
	}
	plan := p.PermissionMode == proto.ModePlan
	n.state.recordDesktopStart(id, dir, s.UpdatedAt, plan, secgate.PlanThenOf(p.PermissionMode, p.PlanThen, proto.PermissionModes))
	if launch != nil {
		if err := launch.RecordLaunchSession(id); err != nil {
			return nil, err
		}
	}
	if path == "" {
		return s, sessionexec.DesktopCreatedError(s, desktop.NoTranscript(id), false)
	}
	if !plan {
		stampDesktopStart(p, id, path)
	}
	n.queueDesktopSettings(id, model, p.Effort)
	if seedErr != nil { // the settings are kept even when recovery sends directly to the retained session
		return s, sessionexec.DesktopCreatedError(s, seedErr, false)
	}
	if err := n.takeDesktopStart(ctx, s, p); err != nil {
		return s, err
	}
	n.notifySessions()
	return s, nil
}

// resumeDesktopSession recovers an interrupted native creation, including a blank session whose setup needs retrying.
func (n *Node) resumeDesktopSession(ctx context.Context, p runtimeStartParams) (*proto.Session, error) {
	id := p.Resume
	if n.sessionScope != nil || !validID(id) {
		return nil, desktop.OutOfScope("This node cannot resume the desktop session.")
	}
	if err := desktop.CheckProjectSelection(p.DesktopProjectID); err != nil {
		return nil, err
	}
	if p.PermissionMode == proto.ModePlan && !n.desktopPlanReady(id) {
		return nil, readonlyStartUnsupported()
	}
	model, err := desktopSettings(p)
	if err != nil {
		return nil, err
	}
	if err := n.state.loaded(ctx); err != nil {
		return nil, err
	}
	st, known := n.state.get(id)
	about := desktop.ReadIndex(n.home).About[id]
	pending := known && st.Launcher == claudeDesktopLauncher && about.Local == ""
	if about.Local == "" && !pending {
		return nil, desktop.UnknownSession()
	}
	s := desktop.NewSession(id, cmp.Or(about.Cwd, st.Cwd), about.Title, model, p.Effort, time.Now())
	s.StartedByPersona, s.Capabilities = known, claudeDesktopCapabilities(claudeDesktopOpens)
	if err := desktop.CheckProject(p.DesktopProjectID, s.Cwd, n.home); err != nil {
		return nil, err
	}
	if pending { // a failed seed can leave its transcript before the start stamps the requested mode
		if p.PermissionMode == proto.ModePlan {
			n.state.confirmDesktopPlan(id, secgate.PlanThenOf(p.PermissionMode, p.PlanThen, proto.PermissionModes))
		} else if path := n.transcriptPath(id); !st.DesktopImportPlan && path != "" {
			stampDesktopStart(p, id, path)
		}
	}
	n.queueDesktopSettings(id, model, p.Effort)
	return s, n.takeDesktopStart(ctx, s, p)
}

// takeDesktopStart has the app import a session whose transcript is ready and sends its first message, if any: that is
// delivered before the start is acknowledged.
func (n *Node) takeDesktopStart(ctx context.Context, s *proto.Session, p runtimeStartParams) error {
	if err := n.ensureDesktopImport(ctx, s.SessionID); err != nil {
		return sessionexec.DesktopCreatedError(s, err, false)
	}
	if p.Resume == "" {
		log.Printf("new desktop session %s in %s: imported by the app", s.SessionID, s.Cwd)
	}
	if strings.TrimSpace(p.Prompt) == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, desktopFirstSendWait)
	defer cancel()
	if err := n.send(ctx, s.SessionID, p.Prompt, nil, sendOpts{}); err != nil {
		log.Printf("new desktop session %s: the first message did not go in: %v", s.SessionID, err)
		return sessionexec.DesktopCreatedError(s, err, true)
	}
	log.Printf("new desktop session %s: the first message went in", s.SessionID)
	return nil
}

// queueDesktopSettings keeps the model and effort a start asked for: the app's plugin sets them once it runs.
func (n *Node) queueDesktopSettings(id, model, effort string) {
	if model != "" {
		n.noteModel(id, model, "")
	}
	if effort != "" {
		n.noteModes(id, "", effort)
	}
	if model != "" || effort != "" {
		n.queueCCPluginSettings(id, model, effort)
	}
}

// ensureDesktopImport retries only the native import for this exact transcript. It never creates a transcript or turn.
func (n *Node) ensureDesktopImport(ctx context.Context, id string) error {
	if n.sessionScope != nil || !validID(id) {
		return desktop.OutOfScope("This node cannot import the desktop session.")
	}
	if done, err := desktop.Importable(desktop.ReadIndex(n.home), id); done || err != nil {
		return err
	}
	if n.state != nil {
		if st, _ := n.state.get(id); st.DesktopImportPlan {
			if err := desktop.StampMode(n.transcriptPath(id), proto.ModePlan); err != nil {
				return fmt.Errorf("could not set Claude Desktop plan mode: %w", err)
			}
		}
	}
	return desktop.Import(ctx, n.home, id, desktopImportWait)
}

// desktopPlanReady requires a current plugin enabled in Desktop's config directory, or a live Desktop plugin
// advertising permission approval for the session being resumed (any Desktop session for a new start).
func (n *Node) desktopPlanReady(id string) bool {
	if n.desktopPluginReady() && ccPluginInstalledFor(n, filepath.Join(n.home, ".claude")) {
		return true
	}
	return slices.ContainsFunc(n.liveClaudes(), func(c claudeProc) bool {
		return (id == "" || id == c.SessionID) && desktop.IsApp(c.Entrypoint) && n.ccPluginPermissionsCapable(c.SessionID, c.pid)
	})
}

// stampDesktopStart writes the mode a session is imported in into its transcript; one that cannot be written leaves the
// app's own.
func stampDesktopStart(p runtimeStartParams, id, path string) {
	if err := desktop.StampMode(path, desktop.StartMode(p.PermissionMode)); err != nil {
		how := "new"
		if p.Resume != "" {
			how = "resume"
		}
		log.Printf("%s desktop session %s: permission mode not written: %v", how, id, err)
	}
}

// desktopStartDir is where a new session of the app runs (codexapp_new reuses it).
func (n *Node) desktopStartDir(dir string) (string, error) {
	return desktop.DesktopNewStartDir(dir, n.home, desktop.DesktopNewScratchDir(n.home, desktop.ReadIndex(n.home).About))
}
