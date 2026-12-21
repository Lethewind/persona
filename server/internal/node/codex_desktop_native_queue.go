package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
)

func missingCodexDesktopBus(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

const codexQueueProbeTimeout = 3 * time.Second
const codexQueueFailedProbeTTL = 15 * time.Second

// A successful probe lasts for the installed build. Failed probes are retried after a short interval.
var queueBuild struct {
	sync.Mutex
	byHome map[string]codexQueueProbe
}

type codexQueueProbe struct {
	info    os.FileInfo
	help    string
	err     error
	retryAt time.Time
}

func unixCodexDesktopQueueCLI(home string) string {
	if home == "" {
		return ""
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	defaultHome := canonicalCodexHome(filepath.Join(userHome, ".codex"), userHome)
	// A bundle can open the default profile. A different profile needs a live desktop route of its own.
	live := false
	if canonicalCodexHome(home, userHome) != defaultHome {
		live = codexDesktopQueueProfileLive(home, defaultHome, userHome)
		if !live {
			return ""
		}
	}
	ctx := context.Background()
	for _, cli := range bundledCodexCLIs() {
		if _, err := codexQueueHelp(ctx, cli, home); err == nil {
			return cli
		}
	}
	if !live && !codexDesktopQueueProfileLive(home, defaultHome, userHome) {
		return ""
	}
	// A PATH CLI cannot open the desktop app. Use it only with a live route for this home.
	if cli := agentExecutableOnDisk("codex"); cli != "" {
		if _, err := codexQueueHelp(ctx, cli, home); err == nil {
			return cli
		}
	}
	return ""
}

func codexDesktopQueueProfileLive(home, defaultHome, userHome string) bool {
	if codexDesktopBusAvailable(home) {
		return true
	}
	target := canonicalCodexHome(home, userHome)
	for _, p := range scanCodexProcesses() {
		if p.desktop && canonicalCodexHome(firstNonEmpty(p.home, defaultHome), userHome) == target && codexQueueDesktopProcess(p.pid, "") {
			return true
		}
	}
	return false
}

func codexQueueHelp(ctx context.Context, cli, home string) (string, error) {
	info, err := os.Stat(cli)
	if err != nil {
		return "", err
	}
	queueBuild.Lock()
	defer queueBuild.Unlock()
	key := cli + "\x00" + home
	if last := queueBuild.byHome[key]; last.info != nil && os.SameFile(last.info, info) && last.info.ModTime() == info.ModTime() && last.info.Size() == info.Size() {
		if last.err == nil || time.Now().Before(last.retryAt) {
			return last.help, last.err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if queueBuild.byHome == nil {
		queueBuild.byHome = map[string]codexQueueProbe{}
	}
	probeCtx, cancel := context.WithTimeout(ctx, codexQueueProbeTimeout)
	defer cancel()
	cmd, err := codexQueueCommand(probeCtx, cli, home, "queue", "--help")
	var out []byte
	if err == nil {
		out, err = cmd.CombinedOutput()
	}
	help := string(out)
	if err != nil {
		err = fmt.Errorf("codex queue --help failed: %w: %s", err, strings.TrimSpace(help))
	} else if !codexdesktop.HasFlag(help, "--resume") && !(codexdesktop.HasFlag(help, "--thread") && codexdesktop.HasFlag(help, "--message")) {
		err = errors.New("this Codex CLI does not support queue delivery; update Codex or reopen the desktop app")
	}
	if ctx.Err() == nil { // A canceled send does not establish a CLI capability.
		queueBuild.byHome[key] = codexQueueProbe{info: info, help: help, err: err, retryAt: time.Now().Add(codexQueueFailedProbeTTL)}
	}
	return help, err
}

func codexQueueCommand(ctx context.Context, cli, home string, args ...string) (*exec.Cmd, error) {
	base := withoutEnv(desktopSeedEnv(os.Environ()), []string{"CODEX_HOME"})
	program, env, err := codexStartProgram(cli, true, append(base, "CODEX_HOME="+home))
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.Env = os.TempDir(), env
	if bin := codexAppNodeBin(cli); bin != "" {
		path := withDirsAfter(envValue(env, "PATH"), []string{bin})
		cmd.Env = append(withoutEnv(env, []string{"PATH"}), "PATH="+path)
	}
	killGroupOnCancel(cmd)
	prepareDesktopChild(cmd)
	return cmd, nil
}

// A bundled app-server launched by Persona is not a desktop owner. Verify the GUI process or its ancestry.
func codexQueueDesktopProcess(pid int, app string) bool {
	for pid > 1 && pid != os.Getpid() {
		path, err := processExecPath(pid)
		if err != nil {
			return false
		}
		if runtime.GOOS == "darwin" {
			bundle := codexdesktop.AppBundle(path)
			if (app == "" || app == bundle) && (filepath.Base(bundle) == "Codex.app" || filepath.Base(bundle) == "ChatGPT.app") &&
				(path == filepath.Join(bundle, "Contents/MacOS/ChatGPT") || path == filepath.Join(bundle, "Contents/MacOS/Codex")) {
				return true
			}
		} else if codexDesktopAppGUI(path) {
			return true
		}
		parent, err := parentPID(pid)
		if err != nil || parent == pid {
			return false
		}
		pid = parent
	}
	return false
}

var codexQueueDesktopWriter = func(ctx context.Context, app string, src codexSource) bool {
	if !rolloutUUID(src.thread) || !codexWriterLockHeldOS(src) {
		return false
	}
	lock := filepath.Join(src.home, "thread-writer-locks", src.thread+".lock")
	lsof := "lsof"
	if runtime.GOOS == "darwin" {
		lsof = "/usr/sbin/lsof"
	}
	probe, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	out, _ := exec.CommandContext(probe, lsof, "-nP", "-t", "--", lock).Output()
	for _, field := range strings.Fields(string(out)) {
		pid, _ := strconv.Atoi(field)
		if codexQueueDesktopProcess(pid, app) {
			return true
		}
	}
	return false
}

func codexQueueThreadCLI(ctx context.Context, cli string, src codexSource) string {
	for _, candidate := range bundledCodexCLIs() {
		if app := codexdesktop.AppBundle(candidate); app != "" && app != codexdesktop.AppBundle(cli) && codexQueueDesktopWriter(ctx, app, src) {
			if _, err := codexQueueHelp(ctx, candidate, src.home); err == nil {
				return candidate
			}
		}
	}
	return cli
}

// A codex:// link carries only a thread ID, so it cannot select a different profile.
func codexQueueDefaultHome(home, user string) bool {
	target := canonicalCodexHome(home, user)
	return target != "" && strings.EqualFold(target, canonicalCodexHome(filepath.Join(user, ".codex"), user))
}

func codexQueueCanOpen(cli, home string) bool {
	return codexQueueCanOpenIn(cli, home, nil)
}

func codexQueueCanOpenIn(cli, home string, pass *codexListPass) bool {
	userHome, err := os.UserHomeDir()
	if runtime.GOOS == "windows" {
		return err == nil && cli != "" && codexQueueDefaultHome(home, userHome)
	}
	return runtime.GOOS == "darwin" && codexdesktop.AppBundle(cli) != "" && err == nil &&
		canonicalCodexHomeIn(home, userHome, pass) == canonicalCodexHomeIn(filepath.Join(userHome, ".codex"), userHome, pass)
}

func (p *codexListPass) desktopQueueAvailable(src codexSource) bool {
	cli := p.desktopQueueCLI(src.home)
	if runtime.GOOS == "windows" {
		// The pass already checked the profile and GUI once for this home.
		return cli != "" && rolloutUUID(src.thread)
	}
	return cli != "" && (codexQueueCanOpenIn(cli, src.home, p) || codexQueueDesktopWriter(context.Background(), "", src))
}

// Target the same bundle as the sender CLI even when a second app handles codex:// links.
var openCodexQueueThread = func(ctx context.Context, cli string, src codexSource) error {
	if runtime.GOOS == "windows" {
		if !rolloutUUID(src.thread) || !codexQueueCanOpen(cli, src.home) || !strings.EqualFold(cli, codexDesktopQueueCLI(src.home)) {
			return errors.New("invalid Windows desktop queue target")
		}
		return openCodexThread(src.thread)
	}
	// A loaded thread already has an owner to drain the queue. Only open a window
	// when necessary, so a phone send to another loaded chat leaves the Mac's focus alone.
	if codexQueueLegacyOwner(ctx, "", src) {
		return nil
	}
	if !codexQueueCanOpen(cli, src.home) {
		return errors.New("no desktop owner for this Codex thread")
	}
	return exec.CommandContext(ctx, "/usr/bin/open", "-a", codexdesktop.AppBundle(cli), "codex://threads/"+src.thread).Run()
}

// enqueueCodexDesktop is the node entry point for native-queue delivery. The
// delivery state machine (pending/uncertain/receipt reconciliation and the CLI
// fallback) lives once in the engine Driver; the map payload is the node
// transport shape and is converted to typed inputs at this boundary.
func (n *Node) enqueueCodexDesktop(ctx context.Context, cli string, src codexSource, input []map[string]any) error {
	return n.cdxDriver().EnqueueCodexDesktop(ctx, cli, toCdxSource(src), cdxTurnInputsFromMaps(input))
}

func codexQueueLegacyOwner(ctx context.Context, cli string, src codexSource) bool {
	if codexQueueDesktopWriter(ctx, codexdesktop.AppBundle(cli), src) {
		return true
	}
	probe, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	c, err := dialCodexDesktop(probe, src.home)
	if err != nil {
		return false
	}
	defer c.close()
	_, err = c.owner(src.thread)
	return err == nil
}
