package node

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/secgate"
)

// Persona's hooks (questions, permission requests and turn ends go to the phone; docs/integrations/claude-integration.md) reach
// the claude it starts as a plugin of their own, loaded for that session only (#1411). A start can give claude any
// number of --plugin-dir, each adding to the rest, but Claude Code keeps only the last --settings: a launcher (an
// alias, or a function in ~/.zshrc, whose words the node cannot read) may pass its own, with the gateway, its token
// and the model in it, and Persona's hooks in a --settings after it dropped all of that ("Not logged in"). A claude
// that does not load plugins (claudeLoadsPlugins, agentplugin.go) still gets them in --settings (launcher_settings.go).

// hooksPluginName is the plugin's name in a session; a session loads one of the two.
const hooksPluginName = "persona-hooks"

// hooksPlugin is the plugin with the hooks of kind's starts: "claude" (the agents Persona starts, the hooks of
// claude-settings.json) or "assistant" (its assistant, assistant-settings.json's).
func (n *Node) hooksPlugin(kind string) string { return filepath.Join(n.dir, kind+"-hooks") }

// hooksPluginFiles is the plugin with hooks (a settings file's "hooks") as files, by path under its directory; its
// version is theirs (a hash), so it changes when they do.
func hooksPluginFiles(hooks any) (map[string][]byte, error) {
	return pluginFiles(hooksPluginName, "Persona's hooks for the sessions it starts: questions, permission requests and turn ends go to the phone", hooks)
}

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
	return pluginFiles(liveRepliesPluginName, "Persona's live replies: an Agent's reply goes to the phone as Claude shows it",
		map[string]any{"MessageDisplay": displayHooks(bin, dir)})
}

// liveRepliesPlugin is the --plugin-dir of the live replies for an Agent's start whose hooks plugin is hooks ("" when
// it has none: a claude that loads no plugins gets its hooks in --settings, and the event is newer than that): "" while
// the setting is off or the plugin is not written.
func (n *Node) liveRepliesPlugin(hooks string) string {
	if hooks == "" || n.live.off.Load() {
		return ""
	}
	dir := filepath.Join(n.dir, liveRepliesDir)
	if _, err := os.Stat(filepath.Join(dir, "hooks", "hooks.json")); err != nil {
		return ""
	}
	return dir
}

// setLiveReplies is node.configure claude_live_replies. The Claude sessions Persona started in herdr get their resume
// command again with the live replies plugin added or dropped, so a restore follows the setting as a start does.
func (n *Node) setLiveReplies(on bool) {
	if n.live.off.Swap(!on) == !on {
		return
	}
	if n.hosts == nil {
		return
	}
	h, ok := n.hosts.Get(host.Herdr).(*herdrHost)
	if !ok || h.Client() == nil {
		return
	}
	type todo struct {
		pane string
		spec claudeLaunch
	}
	var work []todo
	n.mu.Lock()
	for pane, spec := range n.launches {
		if spec.Agent != "" && spec.Agent != "claude" {
			continue
		}
		if d := n.liveRepliesPlugin(spec.Hooks); d != spec.Display {
			spec.Display = d
			n.launches[pane] = spec
			work = append(work, todo{pane, spec})
		}
	}
	n.mu.Unlock()
	if len(work) == 0 {
		return
	}
	n.resumeWait.Add(1)
	go func() {
		defer n.resumeWait.Done()
		for _, w := range work {
			n.reportResume(context.Background(), h, w.pane, w.spec)
		}
	}()
}

// setAgyLiveReplies is node.configure live_replies' Antigravity entry (Settings › Live replies, #26900). Antigravity
// gets no --plugin-dir: the switch covers its ACP stream (session.delta, runtimes_events.go) and the landed-step
// activity its rows show (applyAgyActivity). One already running is not restarted. A real flip pokes every session-list
// watcher so existing terminal rows show or clear that activity at once instead of waiting for another step to land.
func (n *Node) setAgyLiveReplies(on bool) {
	if n.live.agyOff.Swap(!on) == !on {
		return
	}
	for _, sig := range n.signalSnapshot() {
		sig.Poke(false)
	}
}

// pluginFiles builds a hook plugin's manifest and hooks.json. The hashing and
// file layout live in internal/hooks (PluginFiles); the node keeps its indented
// JSON formatting via marshalJSON.
func pluginFiles(name, description string, hooksPayload any) (map[string][]byte, error) {
	return hooks.PluginFiles(name, description, hooksPayload, marshalJSON)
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
		worktreeCwd = n.pluginWorktreeStartCwd(cwd)
	}
	if _, err := os.Stat(filepath.Join(plugin, "hooks", "hooks.json")); err != nil || !n.claudeLoadsPlugins(ctx) {
		return n.mergeClaudeStartSettings(ctx, launcher, ours, cwd, worktreeCwd, configDir...), ""
	}
	if m, ok := n.managedLauncher(launcher); ok {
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

func (n *Node) readonlyHooksPlugin() string {
	return secgate.EnsureReadonlyPlugin(filepath.Join(n.dir, "claude-hooks", "readonly"), readonlyPreToolEntry(runtime.GOOS, n.bin, n.dir), func(p string, b []byte) error {
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		return writeFileAtomic(p, b)
	})
}

func (n *Node) claudeReadonlyStartSettings(settings string) (string, error) {
	return secgate.WriteReadonlySettings(settings, readonlyPreToolEntry(runtime.GOOS, n.bin, n.dir), os.ReadFile, func(b []byte) (string, error) {
		return writeModelSettings(n.dir, "readonly", b)
	})
}
