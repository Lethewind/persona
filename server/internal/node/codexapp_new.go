package node

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
)

// A new chat in the Codex App, started from the phone (docs/integrations/codex.md "New chats in the Codex App", #5726). The
// App takes no chat with a first message from outside: codex://new only fills its composer, and its codex_app MCP
// channel takes only the App's own processes. It does list any chat its Codex home has from an interactive source
// (vscode among them: what an app-server's threads are), opens one at codex://threads/<id>, and runs a turn in one it
// has loaded when a follower asks (thread-follower-start-turn, codex_desktop.go). So a start with codexAppLauncher:
//
//  1. starts the chat with the App's own codex (its bundled CLI, as `codex app-server` over stdio, client
//     codexAppClient): thread/start in the folder, then thread/name/set with the title, which writes the chat (Codex
//     writes one at its first turn otherwise); no model request; the app-server exits;
//  2. sends the first message as to any chat of the App (sendCodexDesktop): the App opens it (in front), and runs the
//     turn. Until then the App does not list it: a chat with no message is not in its sidebar.
//
// The chat is in the App's sidebar in the project its folder is in, or among the chats in no project, and the App runs
// it with its own settings. Persona lists it as one of the App's chats by its originator (codexdesktop.Origin.persona).

// codexAppLauncher is the launcher a computer whose Codex App runs offers (launchers.list), codexAppSource its Source;
// codexAppClient is the client name the chats are started with, which Codex writes as their originator.
const (
	codexAppLauncher = "codex-app"
	codexAppSource   = "codex_app"
	codexAppClient   = "persona_codex_app"
)

// codexAppModelLocked says why New Agent's model does not apply to the launcher; codexAppCheckMsg why Settings ›
// Models' Test has nothing to run for it.
const (
	codexAppModelLocked = "Codex App 用它自己选的模型运行这个对话。"
	codexAppCheckMsg    = "这个启动器在 Codex App 里新开对话，用的是 App 自己的设置，没有可以单独测试的命令。"
)

var (
	// codexAppSeedWait bounds the App's codex starting the chat.
	codexAppSeedWait = 30 * time.Second

	// codexAppCLI is the Codex CLI the App bundles (the same version as the App's own app-server), else one on PATH or
	// where Codex installs (a variable: tests use their own).
	codexAppCLI = func() (string, error) {
		if p := codexAppCLIOnDisk(); p != "" {
			return p, nil
		}
		return agentExecutable("codex")
	}

	// bundledCodexCLI is the Codex CLI a desktop app bundles on a Mac, "" when there is none (a variable: tests use
	// their own). Its base name is codex, so herdr, codex-start and codexEffortInherited take it for plain codex.
	bundledCodexCLI = func() string {
		if paths := bundledCodexCLIs(); len(paths) > 0 {
			return paths[0]
		}
		return ""
	}

	bundledCodexCLIs = func() []string {
		if runtime.GOOS != "darwin" {
			return nil
		}
		return codexMacCLIs(os.Stat)
	}

	// seedCodexAppChat starts a chat named title in dir with codex in home, and returns its thread id (a variable:
	// tests start their own).
	seedCodexAppChat          = startCodexAppChat
	seedCodexAppChatInProject = startCodexAppChatInProject
)

// Find the chat creation CLI without running shell startup files.
func codexAppCLIOnDisk() string {
	if runtime.GOOS == "windows" {
		if p := codexstart.BundledAppCLI(); p != "" {
			return p
		}
	}
	if p := bundledCodexCLI(); p != "" {
		return p
	}
	return agentExecutableOnDisk("codex")
}

// Prefer Codex's own bundle, then the older ChatGPT bundle. Keep discovery shared with queue delivery.
func codexMacCLIs(stat func(string) (os.FileInfo, error)) []string {
	return codexstart.MacCLIs(stat)
}

// isCodexAppLauncher: name is the Codex App's launcher, not a login shell's of that name.
func isCodexAppLauncher(name string) bool {
	return name == codexAppLauncher && !shellLauncherNames()[name]
}

// withCodexAppLauncher is list with the Codex App's launcher after it, on a computer whose App runs for this node's
// Codex home and where a Codex CLI to start chats with is found; added reports whether it was.
// A launcher of the login shell's with its name is left as it is: that one runs.
func (n *Node) withCodexAppLauncher(list []proto.Launcher) (out []proto.Launcher, added bool) {
	if n.sessionScope != nil || slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == codexAppLauncher }) {
		return list, false
	}
	if _, _, err := codexAppStartCLI(n.codexHome()); err != nil {
		return list, false
	}
	return append(slices.Clone(list), proto.Launcher{Name: codexAppLauncher, Source: codexAppSource, Agent: "codex", DisplayName: "Codex App"}), true
}

// Use the same installation to seed and queue a Windows chat. An older CLI
// under LocalAppData may still be present after the packaged app updates.
func codexAppStartCLI(home string) (cli string, windowsQueue bool, err error) {
	if runtime.GOOS == "windows" && !codexdesktop.CodexDesktopBusAvailable(home) {
		cli = codexdesktop.CodexDesktopQueueCLI(home)
		if cli == "" {
			return "", false, errors.New("no Codex Desktop queue for this profile")
		}
		return cli, true, nil
	}
	if runtime.GOOS != "windows" && !codexdesktop.CodexDesktopAvailable(home) {
		return "", false, errors.New("Codex Desktop is unavailable")
	}
	cli, err = codexAppCLI()
	return cli, false, err
}

// startInCodexApp starts a new chat in the Codex App for a start with its launcher; handled false for any other start
// (and a resume: a chat of the App is continued by a message, codex_desktop.go).
func (n *Node) startInCodexApp(ctx context.Context, p runtimeStartParams, nameHint string) (s *proto.Session, err error, handled bool) {
	if !isCodexAppLauncher(p.Launcher) || p.Resume != "" {
		return nil, nil, false
	}
	s, err = n.newCodexAppChat(ctx, p, nameHint)
	return s, err, true
}

func (n *Node) newCodexAppChat(ctx context.Context, p runtimeStartParams, nameHint string) (*proto.Session, error) {
	if n.sessionScope != nil {
		return nil, refusal("desktop_scope_unavailable", "Desktop sessions are unavailable in a scoped node.", nil)
	}
	home := n.codexHome()
	projectID, err := codexdesktop.ParseProjectID(home, p.DesktopProjectID,
		func(h string) string { return canonicalCodexHome(h, "") },
		func(h, id string) string { return codexDesktopProjectID(h, id) },
		func(h string) (codexdesktop.ProjectSnapshot, error) {
			return codexDesktopProjectSnapshot(h)
		})
	if err != nil {
		return nil, err
	}
	if !codexdesktop.CodexDesktopAvailable(home) {
		return nil, codexdesktop.CodexDesktopUnavailable(ctx)
	}
	gate := codexstart.NewChatStartGate(p.Prompt, p.Model, p.Effort, p.PermissionMode)
	if gate.PlanMode() {
		// The App runs the chat in its own mode, and a plan waiting for approval there could not be answered here.
		return nil, readonlyStartUnsupported()
	}
	prompt := gate.Prompt()
	if gate.EmptyPrompt() {
		// The App lists a chat once it has a message: one with none would be nowhere to be seen.
		return nil, refusal("codex_needs_prompt", "在 Codex App 里新开对话需要第一条消息，这次没有发送。", nil)
	}
	model, effort := gate.Model(), gate.Effort()
	if gate.HasModelSetting() && runtime.GOOS != "windows" && !codexdesktop.CodexDesktopBusAvailable(home) {
		return nil, codexdesktop.CodexDesktopUnavailable(ctx)
	}
	if gate.InvalidModel() {
		return nil, fmt.Errorf("invalid model %q", model)
	}
	cli, winQueue, err := codexAppStartCLI(home)
	if err != nil {
		return nil, fmt.Errorf("没找到 Codex（codex 命令），不能在 Codex App 里新开对话：%v", err)
	}
	title := desktop.PromptTitle(cmp.Or(prompt, nameHint), "")
	dir, err := n.codexAppStartDir(p.Cwd, cmp.Or(prompt, nameHint))
	if err != nil {
		return nil, err
	}
	backend := localws.LaunchFrom(ctx)
	if backend != nil {
		if err := backend.BeforeDispatch(""); err != nil {
			return nil, err
		}
	}
	var thread string
	var seedRetry *bool
	if winQueue && (model != "" || effort != "") {
		thread, err = seedCodexAppWithSettings(ctx, cli, home, dir, title, projectID, model, effort)
		seedRetry = new(err != nil)
		if err == nil {
			err = verifyCodexSeedSettings(ctx, home, thread, model, effort)
		}
	} else if projectID == "" {
		thread, err = seedCodexAppChat(ctx, cli, home, dir, title)
	} else {
		thread, err = seedCodexAppChatInProject(ctx, cli, home, dir, title, projectID)
	}
	if err != nil && !validID(thread) {
		if maybeDelivered(err) {
			return nil, err
		}
		return nil, fmt.Errorf("Codex 没能新开对话：%v", err)
	}
	if !validID(thread) {
		return nil, uncertain(errors.New("Codex returned no valid identifier for the new desktop chat"))
	}
	s := &proto.Session{SessionID: n.codexPublicID(home, thread), Cwd: dir, Title: title, Agent: "codex",
		Launcher: codexAppLauncher, Status: proto.StatusIdle, StartedByPersona: true, UpdatedAt: time.Now().UTC()}
	pendingModel, pendingEffort := "", ""
	var seedRetryValue *bool
	if !winQueue || err != nil {
		pendingModel, pendingEffort = model, effort
		seedRetryValue = seedRetry
	}
	n.state.RecordCodexAppStart(s.SessionID, codexAppLauncher, dir, s.UpdatedAt, pendingModel, pendingEffort, seedRetryValue)
	if backend != nil {
		if receiptErr := backend.RecordLaunchSession(s.SessionID); receiptErr != nil {
			return nil, receiptErr
		}
	}
	if err != nil {
		return s, sessionexec.DesktopCreatedError(s, err, false)
	}
	log.Printf("new Codex App chat %s in %s", thread, dir)
	publicID := n.codexPublicID(home, thread)
	src := codexSource{home: home, thread: thread, path: rolloutPath(home, thread)}
	if err := n.finishCreatedCodexAppSettings(ctx, publicID, src); err != nil {
		log.Printf("new Codex App chat %s: initial settings (%q, %q) did not take: %v", thread, model, effort, err)
		return s, sessionexec.DesktopCreatedError(s, err, false)
	}
	pick := n.codexAppPickOf(publicID)
	s.Model, s.Effort = cmp.Or(pick.Model(), model), cmp.Or(pick.Effort(), effort)
	if err := n.sendCodexDesktop(ctx, src, p.Prompt, nil); err != nil {
		log.Printf("new Codex App chat %s: the first message did not go in: %v", thread, err)
		return s, sessionexec.DesktopCreatedError(s, err, true)
	}
	n.notifyCodex()
	s.Status = proto.StatusWorking
	return s, nil
}

// A thread whose creation reached the desktop may have no rollout yet (for example, naming failed).
// Keep its first-message retry on the owning App even before the normal catalog can recognize it.
func (n *Node) sendCreatedCodexApp(ctx context.Context, id, text string, images []proto.Image, steer bool) (bool, error) {
	if n.state == nil {
		return false, nil
	}
	if err := n.state.Loaded(ctx); err != nil {
		return true, err
	}
	state, known := n.state.Get(id)
	if !known || state.Launcher() != codexAppLauncher {
		return false, nil
	}
	if n.sessionScope != nil || n.codexBlocked(id) {
		return true, refusal("codex_read_only", "The desktop session is outside this node's scope or has an identity conflict.", nil)
	}
	refs, err := assistantskills.References(text)
	if err != nil {
		return true, localext.SelectionError(err)
	}
	if len(refs) > 0 {
		return true, localext.SelectionError(assistantskills.ErrReference)
	}
	src, known := n.codexSource(id)
	if !known {
		return true, refusal("codex_read_only", "The desktop session's source is not available yet. Reopen it in Codex before sending.", nil)
	}
	if err := n.finishCreatedCodexAppSettings(ctx, id, src); err != nil {
		return true, err
	}
	return true, n.sendCodexDesktopFollowup(ctx, id, src, text, images, steer)
}

// finishCreatedCodexAppSettings recovers initial setup on the original native thread. Requested values are kept
// separately from confirmed settings, so a failed readback never silently sends its first message on another model.
func (n *Node) finishCreatedCodexAppSettings(ctx context.Context, id string, src codexSource) error {
	state, _ := n.state.Get(id)
	model, effort := state.DesktopPendingModel(), state.DesktopPendingEffort()
	if model == "" && effort == "" {
		return nil
	}
	// Keep the original queue-only contract even if the follower appears after restart.
	if state.DesktopSeedRetry() != nil || (runtime.GOOS == "windows" && !codexdesktop.CodexDesktopBusAvailable(src.home)) {
		if err := verifyCodexSeedSettings(ctx, src.home, src.thread, model, effort); err != nil {
			if state.DesktopSeedRetry() == nil || !*state.DesktopSeedRetry() || !rolloutUUID(src.thread) || state.Launcher() != codexAppLauncher {
				return err
			}
			cli := codexdesktop.CodexDesktopQueueCLI(src.home)
			if cli == "" {
				return codexdesktop.CodexDesktopUnavailable(ctx)
			}
			if err := withCodexAppServer(ctx, cli, src.home, state.Cwd(), func(call codexAppCall) error {
				return codexdesktop.RecoverSeed(ctx, call, src.thread, codexAppClient, model, effort)
			}); err != nil {
				return err
			}
			// An acknowledged update must never be repeated for a delayed readback.
			n.state.NoteDesktopSeed(id, model, effort, false)
			if err := verifyCodexSeedSettings(ctx, src.home, src.thread, model, effort); err != nil {
				return err
			}
		}
	} else if err := n.setCodexDesktopSettings(ctx, id, src, model, effort); err != nil {
		return err
	}
	n.state.NoteDesktopSeed(id, model, effort, true)
	return nil
}

// codexAppStartDir is where a new chat of the App runs: dir as for the desktop app's (desktopStartDir: there, or a new
// folder in one that is); with none, a folder of its own where the App keeps a chat in no project,
// ~/Documents/Codex/<date>/<slug of its first message's first line>, made now.
func (n *Node) codexAppStartDir(dir, first string) (string, error) {
	if strings.TrimSpace(dir) != "" {
		return n.desktopStartDir(dir)
	}
	return codexstart.NewChatHomeDir(n.home, first)
}

// startCodexAppChat runs `codex app-server` (stdio, JSON lines) in dir for home, starts a thread there and names it
// title, which writes it, then ends the app-server. It never starts a turn.
func startCodexAppChat(ctx context.Context, cli, home, dir, title string) (string, error) {
	return startCodexAppChatInProject(ctx, cli, home, dir, title, "")
}

func startCodexAppChatInProject(ctx context.Context, cli, home, dir, title, projectID string) (string, error) {
	return seedCodexAppWithSettings(ctx, cli, home, dir, title, projectID, "", "")
}

// The sidebar cache may predate this thread. A queue cannot correct the model
// after delivery, so verify the saved selection before sending the first turn.
func verifyCodexSeedSettings(ctx context.Context, home, thread, model, effort string) error {
	if !rolloutUUID(thread) {
		return errors.New("invalid desktop thread ID")
	}
	rows, err := readCodexThreads(ctx, codexAppDBPath(home), "archived = 0 AND id = '"+thread+"'")
	if err != nil {
		return fmt.Errorf("read Codex Desktop settings: %w", err)
	}
	saved, ok := rows[thread]
	return codexdesktop.CheckSettings(ok, model, effort, saved.Model, saved.Effort)
}

// Apply settings only while creating a new thread, before the desktop owns it.
func seedCodexAppWithSettings(ctx context.Context, cli, home, dir, title, projectID, model, effort string) (string, error) {
	thread := ""
	err := withCodexAppServer(ctx, cli, home, dir, func(call codexAppCall) error {
		if err := codexdesktop.CheckSeedEffort(ctx, call, model, effort); err != nil {
			return err
		}
		params := map[string]any{"cwd": dir}
		projects, err := codexdesktop.ListProjects(codexdesktop.ProjectCall(call))
		if err != nil {
			var rpcErr *codexAppServerError
			if projectID != "" || !errors.As(err, &rpcErr) || rpcErr.Code != -32601 {
				return err
			}
		} else {
			project, err := codexdesktop.SelectProject(projects, dir, projectID, realPath)
			if err != nil {
				return err
			}
			if project != "" {
				params["projectId"] = project
			}
		}
		var started struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		if err := call("thread/start", params, &started); err != nil {
			var rejected *codexAppServerError
			if !errors.As(err, &rejected) {
				return uncertain(fmt.Errorf("the desktop may have created the chat before its response was lost: %w", err))
			}
			return err
		}
		if !validID(started.Thread.ID) {
			return errors.New("thread/start: no valid thread")
		}
		thread = started.Thread.ID
		return codexdesktop.FinishSeed(call, thread, title, model, effort)
	})
	return thread, err
}

// codexStdio is a short-lived, initialized app-server client used by both native metadata operations and model/list.
// Requests are sequential and bounded; it never resumes a desktop-owned thread or sends its model turns.
type codexStdio struct {
	ctx    context.Context
	cancel context.CancelFunc
	cmd    *exec.Cmd
	in     io.WriteCloser
	lines  *bufio.Scanner
	next   int
}

func startCodexStdio(ctx context.Context, cli, home, dir string) (*codexStdio, error) {
	return startCodexStdioWithEnv(ctx, cli, home, dir, nil)
}

func startCodexStdioWithEnv(ctx context.Context, cli, home, dir string, extraEnv []string) (*codexStdio, error) {
	ctx, cancel := context.WithTimeout(ctx, codexAppSeedWait)
	seedEnv := codexstart.ComposeSeedEnv(desktopSeedEnv(os.Environ()), extraEnv, home)
	program, env, err := codexstart.StartProgram(cli, true, seedEnv)
	if err != nil {
		cancel()
		return nil, err
	}
	cmd := exec.CommandContext(ctx, program, "app-server")
	cmd.Dir, cmd.Env = dir, env
	cmd.Env = codexstart.WithAppNodeBin(cmd.Env, cli)
	killGroupOnCancel(cmd)
	prepareDesktopChild(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		_ = in.Close()
		return nil, err
	}
	stopGroup := cmd.Cancel
	cmd.Cancel = sync.OnceValue(func() error {
		// A CLI launcher can fork a child that keeps both pipes open. Close our ends even if the group is gone.
		_ = in.Close()
		_ = out.Close()
		if err := stopGroup(); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	})
	if err := cmd.Start(); err != nil {
		cancel()
		_ = in.Close()
		_ = out.Close()
		return nil, err
	}
	lines := bufio.NewScanner(out)
	lines.Buffer(make([]byte, 64<<10), 64<<20)
	s := &codexStdio{ctx: ctx, cancel: cancel, cmd: cmd, in: in, lines: lines}
	if err := s.call(ctx, "initialize", map[string]any{
		"clientInfo":   map[string]any{"name": codexAppClient, "title": "Persona", "version": "1"},
		"capabilities": map[string]any{"experimentalApi": true}, // project/* requires this capability
	}, nil); err != nil {
		s.close()
		return nil, err
	}
	if _, err := in.Write([]byte("{\"method\":\"initialized\"}\n")); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (s *codexStdio) close() {
	s.cancel()
	_ = s.cmd.Cancel()
	_ = s.cmd.Wait()
}

// call skips notifications and other responses until this request's answer. Canceling a call ends the short exchange.
func (s *codexStdio) call(ctx context.Context, method string, params, into any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, s.cancel)
	defer stop()
	s.next++
	reply, matched, err := codexstart.Request(s.in, s.lines, s.next, method, params, into)
	if err != nil {
		return err
	}
	if matched {
		if reply.IsError() {
			return &codexAppServerError{Method: method, Code: reply.Code(), Message: reply.Message()}
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if err := s.lines.Err(); err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	return fmt.Errorf("%s: app-server closed before answering", method)
}
