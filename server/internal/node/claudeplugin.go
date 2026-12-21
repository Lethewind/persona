package node

import (
	"context"
	"io"
	"log"
	"os"
	"runtime"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/agentexec/claude"
	"github.com/nwverse/persona/server/internal/claudeplugin"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Persona plugin for Claude Code (internal/claudeplugin, docs/operations/link.md "Claude Code plugin"): the
// resident node keeps it installed itself and reports its state in node.info and "claude.plugin"; `personad
// claude-plugin` / `persona-link plugin` check and change it by hand.

// claudePluginKeeper is the resident node's keeper (nil in a node that is not resident).
var claudePluginKeeper atomic.Pointer[claudeplugin.Keeper]

var claudePluginAuto = runtime.GOOS == "darwin" || runtime.GOOS == "windows" || runtime.GOOS == "linux"

// ClaudePluginManager builds the plugin's manager for this computer (config dirs, CLI, carried bundle).
func ClaudePluginManager(logf func(string, ...any)) *claudeplugin.Manager {
	home := userHome()
	data := identity.DataDir(home)
	bundle, err := claudeplugin.Embedded()
	if err != nil && logf != nil {
		logf("claude plugin: the plugin this build carries is unreadable: %v", err)
	}
	m := &claudeplugin.Manager{
		DataDir:     data,
		Bundle:      bundle,
		Dirs:        claudePluginDirs(home, data, os.Getenv("CLAUDE_CONFIG_DIR")),
		Logf:        logf,
		DefaultAuto: claudePluginAuto,
		InUse:       claudeConfigDirInUse(home, scanClaudeProcesses, answersPluginAsk),
	}
	m.FindClaude = func(ctx context.Context) (claudeplugin.Claude, bool) {
		var extra []string
		launcherCache.Lock()
		for _, l := range launcherCache.list {
			if l.Agent == "" || l.Agent == "claude" {
				extra = append(extra, l.ConfigDir)
			}
		}
		launcherCache.Unlock()
		m.Dirs = claudePluginDirs(home, data, os.Getenv("CLAUDE_CONFIG_DIR"), extra...)
		return findClaudeCLI(ctx)
	}
	return m
}

// claudeConfigDirInUse adapts the node process scan to the sink's lazy path predicate.
func claudeConfigDirInUse(home string, scan func() map[int]procEnv, answers func(pid int) bool) func(dir string) bool {
	return claude.ConfigDirInUse(home, func() map[int]string {
		procs := scan()
		dirs := make(map[int]string, len(procs))
		for pid, pe := range procs {
			dirs[pid] = pe.ConfigDir
		}
		return dirs
	}, answers)
}

// isTempClaudeDir excludes disposable profiles, including symlinks into temporary roots.
func isTempClaudeDir(dir string) bool { return claude.IsTempClaudeDir(dir) }

// tempClaudeDir is the isTempClaudeDir seam; tests under t.TempDir() replace it to count that dir as a user's.
var tempClaudeDir = claude.IsTempClaudeDir

var claudePluginDirs = func(home, data, env string, extra ...string) []string {
	return claude.PluginDirs(home, data, env, tempClaudeDir, extra...)
}

// findClaudeCLI picks the newest CLI on PATH (agentExecutable) or the desktop app's copy.
var findClaudeCLI = func(ctx context.Context) (claudeplugin.Claude, bool) {
	return claude.FindClaudeCLI(ctx, claudeExecutable, userHome())
}

// claudeDesktopCLIs are the desktop app's bundled CLIs, newest first; the glob/order core is in the sink.
var claudeDesktopCLIs = func(goos, home string) []string {
	return claude.DesktopCLIsIn(goos, desktopDataDirs(goos, home))
}

var claudeDesktopCLIsIn = claude.DesktopCLIsIn
var desktopCLIVersion = claude.DesktopCLIVersion

// StartClaudePlugin starts the resident node's keeper (runResident).
func StartClaudePlugin(ctx context.Context, logger *log.Logger) {
	k := claudeplugin.NewKeeper(ClaudePluginManager(logger.Printf))
	claudePluginKeeper.Store(k)
	go k.Run(ctx)
	k.Wake()
}

// claudePluginStatus is node.info's claude_plugin: the keeper's latest, else the last check's file; nil if none.
func (n *Node) claudePluginStatus() *proto.ClaudePlugin {
	if k := claudePluginKeeper.Load(); k != nil {
		return k.Status()
	}
	st, err := claudeplugin.ReadStatus(n.dir)
	if err != nil {
		return nil
	}
	return st
}

// watchClaudePlugin tells the hub each new status while this connection lasts.
func (n *Node) watchClaudePlugin(ctx context.Context) {
	k := claudePluginKeeper.Load()
	if k == nil {
		return
	}
	binding := pluginAskNode.Bind(n.answersPluginAskFor) // the keeper's InUse asks it which sessions it answers (claudeplugin_ask.go)
	defer binding.Release()
	stop := k.Subscribe(func(st proto.ClaudePlugin) { _ = n.peer.Notify("claude.plugin", st) })
	<-ctx.Done()
	stop()
}

// ClaudePluginCommand is `claude-plugin <op>` (nodecmd): the status after op, as JSON.
func ClaudePluginCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	logger := log.New(stderr, "", 0)
	return claudeplugin.Command(ctx, ClaudePluginManager(logger.Printf), args, stdout, stderr)
}
