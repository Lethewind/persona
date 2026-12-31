package node

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// Persona's hooks reach Claude as a per-session --plugin-dir when supported so launcher --settings stay intact;
// older Claude builds fall back to merged --settings (launcher_settings.go).

// hooksPluginName is the plugin's name in a session; a session loads one of the two.
const hooksPluginName = "persona-hooks"

// hooksPlugin is the plugin with the hooks of kind's starts: "claude" (the agents Persona starts, the hooks of
// claude-settings.json) or "assistant" (its assistant, assistant-settings.json's).
func (n *Node) hooksPlugin(kind string) string { return filepath.Join(n.dir, kind+"-hooks") }

// The live replies of the Agents Persona starts (livereply.go, #1309) come from Claude Code's MessageDisplay hook, in a
// plugin of its own that a start loads only while the machine's setting is on (Settings › Claude Code, node.configure
// claude_live_replies; on unless the user turned it off). Registering the hook costs the terminal something: Claude
// then shows a reply a batch of lines at a time, each once the hook is done, instead of token by token. Claude reads
// plugins when it starts, so the setting reaches a session at its next start (herdr's restore included: the resume
// command is given again when it changes, setLiveReplies); one already running keeps what it started with.
const (
	liveRepliesPluginName = "persona-live-replies"
	liveRepliesDir        = "claude-live-replies" // under the node's directory, beside claude-hooks
)

// liveRepliesPluginFiles is the live replies plugin for a claude whose hook program is bin, of the node whose directory
// is dir.
func liveRepliesPluginFiles(bin, dir string) (map[string][]byte, error) {
	return hooks.PluginFiles(liveRepliesPluginName, "Persona's live replies: an Agent's reply goes to the phone as Claude shows it",
		map[string]any{"MessageDisplay": secgate.DisplayHooks(bin, dir, nodeclient.HomeFlag)}, marshalJSON)
}

func (n *Node) liveRepliesPlugin(hooks string) string {
	if hooks == "" {
		return ""
	}
	return secgate.LiveRepliesPluginDir(n.dir, liveRepliesDir, hooks, n.liveBook.Off(), false, os.Stat)
}

// setLiveReplies is node.configure claude_live_replies. The Claude sessions Persona started in herdr get their resume
// command again with the live replies plugin added or dropped, so a restore follows the setting as a start does.
func (n *Node) setLiveReplies(on bool) {
	if n.liveBook.SetOff(!on) == !on {
		return
	}
	h, ok := n.classicHerdr()
	if !ok {
		return
	}
	changed := n.launches.Redisplay(func(hooks string, skip bool) string {
		return secgate.LiveRepliesPluginDir(n.dir, liveRepliesDir, hooks, n.liveBook.Off(), skip, os.Stat)
	})
	if len(changed) == 0 {
		return
	}
	n.resumeWait.Go(func() {
		for pane, spec := range changed {
			n.reportResume(context.Background(), h, pane, spec)
		}
	})
}

// setAgyLiveReplies is node.configure live_replies' Antigravity entry (Settings › Live replies, #26900). Antigravity
// gets no --plugin-dir: the switch covers its ACP stream (session.delta, runtimes_events.go) and the landed-step
// activity its rows show (applyAgyActivity). One already running is not restarted. A real flip pokes every session-list
// watcher so existing terminal rows show or clear that activity at once instead of waiting for another step to land.
func (n *Node) setAgyLiveReplies(on bool) {
	if n.liveBook.SetAgyOff(!on) == !on {
		return
	}
	for _, sig := range n.signalSnapshot() {
		sig.Poke(false)
	}
}

// claudeStartSettings is how a claude start of launcher gets Persona's hooks for kind ("claude" / "assistant") and a
// managed launcher's gateway: settings is the --settings to pass and hooks the --plugin-dir, "" for none.
//
// With a claude that loads plugins, the hooks are their plugin. Managed launchers pass their gateway env, and a
// plain or managed Claude in a plugin worktree excludes external instruction files. External launchers keep their own
// --settings. Without a hooks plugin, merge the hooks file with the launcher's settings as needed.
func (n *Node) claudeStartSettings(ctx context.Context, launcher, kind, cwd string, configDir ...string) (settings, hooks string) {
	ours := filepath.Join(n.dir, kind+"-settings.json")
	plugin := n.hooksPlugin(kind)
	worktreeCwd := ""
	if kind == "claude" {
		worktreeCwd = claude.PluginWorktreeStartCwd(cwd, n.pluginWorktreesDir())
	}
	if _, err := os.Stat(filepath.Join(plugin, "hooks", "hooks.json")); err != nil || !n.claudeLoadsPlugins(ctx) {
		return n.mergeClaudeStartSettings(ctx, launcher, ours, cwd, worktreeCwd, configDir...), ""
	}
	if !n.claudeNativeHookArgs(ctx) {
		if plugin = n.shellHooksPlugin(kind); plugin == "" {
			return n.mergeClaudeStartSettings(ctx, launcher, ours, cwd, worktreeCwd, configDir...), ""
		}
	}
	if m, ok := n.managed.Launcher(launcher); ok && !m.Local {
		if path, err := n.mergeManagedStartSettings(launcher, m, "", worktreeCwd, configDir...); err != nil {
			n.logf("launcher %s: its gateway not written for the start: %v", launcher, err)
		} else {
			settings = path
		}
	} else if worktreeCwd != "" && (launcher == "" || launcher == "claude") {
		if path, err := n.plainPluginWorktreeSettings("", worktreeCwd); err != nil {
			n.logf("Claude plugin worktree settings not written: %v", err)
		} else {
			settings = path
		}
	}
	return settings, plugin
}

func (n *Node) shellHooksPlugin(kind string) string {
	dir := filepath.Join(n.hooksPlugin(kind), secgate.ShellHooksSubdir)
	cmd := secgate.HookCmd(n.bin, n.dir, "hook", shellQuote, rootAssign)
	pHooks := secgate.PluginHooksForOS(runtime.GOOS, false, n.bin, n.dir, cmd, nodeclient.HomeFlag, nodeclient.ResultContextFlag, cuaMCPMatcher)
	return secgate.EnsureHooksPlugin(dir, hooksPluginName, hooksPluginDescription, pHooks, marshalJSON, writeNodePluginFile)
}

func (n *Node) readonlyHooksPlugin(hooksDir string) string {
	dir, native := secgate.ReadonlyPluginTarget(n.hooksPlugin("claude"), hooksDir, runtime.GOOS)
	cmd := secgate.HookCmd(n.bin, n.dir, "hook "+nodeclient.DispatchReadonlyFlag, shellQuote, rootAssign)
	entry := secgate.ReadonlyPreToolEntryFor(runtime.GOOS, native, n.bin, n.dir, cmd, nodeclient.HomeFlag, nodeclient.DispatchReadonlyFlag)
	return secgate.EnsureReadonlyPlugin(dir, entry, writeNodePluginFile)
}

func (n *Node) claudeReadonlyStartSettings(settings string) (string, error) {
	cmd := secgate.HookCmd(n.bin, n.dir, "hook "+nodeclient.DispatchReadonlyFlag, shellQuote, rootAssign)
	entry := secgate.ReadonlyPreToolEntryFor(runtime.GOOS, false, n.bin, n.dir, cmd, nodeclient.HomeFlag, nodeclient.DispatchReadonlyFlag)
	return secgate.WriteReadonlySettings(settings, entry, os.ReadFile, func(b []byte) (string, error) {
		return writeModelSettings(n.dir, "readonly", b)
	})
}
