package node

import (
	"context"
	"maps"
	"os/exec"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func readonlyStartUnsupported() error {
	return refusal("readonly_unsupported", i18n.T(i18n.Default, "rpc-errors.readonly_unsupported"), nil)
}

func agyPathPlanUnsupported(path string) bool {
	if path == "" {
		return false
	}
	head, err := scriptHead(path)
	if err != nil {
		return err.Error() != "not a script" || !panebind.IsNativeExecutablePath(path)
	}
	w, ok := wrapperScript(head)
	if !ok || w.agent != agyAgent || w.branch || w.envUnknown || !forwardsArgs(w.args) || panebind.AgyPlanArgvConflict(w.args) {
		return true
	}
	return slices.ContainsFunc(w.args, func(arg string) bool {
		return !isScriptArgs(arg) && strings.ContainsAny(arg, "$`*?[")
	})
}

func (n *Node) ensureLaunchersLoaded(ctx context.Context) {
	launcherCache.Lock()
	loaded := !launcherCache.at.IsZero()
	launcherCache.Unlock()
	if !loaded {
		_, _ = n.launchers(ctx)
	}
}

func (n *Node) agyCanonicalShellOverridden(ctx context.Context) bool {
	n.ensureLaunchersLoaded(ctx)
	launcherCache.Lock()
	failed := launcherCache.at.IsZero() || launcherCache.failed || launcherCache.scripts[agyAgent] != ""
	_, proxySafe := launcherCache.agyEnvs[agyAgent]
	agyBin := launcherCache.agyBin
	shellTaken := false
	if !failed && !proxySafe {
		for _, l := range launcherCache.list {
			if l.Name == agyAgent && l.Agent == agyAgent && l.Source == "zshrc" && !l.RuntimeFallback {
				shellTaken = true
				break
			}
		}
	}
	launcherCache.Unlock()
	if failed || shellTaken || agyPathPlanUnsupported(agyBin) {
		return true
	}
	if p, err := exec.LookPath(agyAgent); err == nil && p != agyBin && agyPathPlanUnsupported(p) {
		return true
	}
	return false
}

// agyPlanStartAllowed reports whether a new terminal Antigravity start on launcher can safely run with --mode plan.
// Launchers carrying conflicting permission flags or opaque custom scripts/aliases are refused fail-closed.
func (n *Node) agyPlanStartAllowed(ctx context.Context, launcher string, argv []string) bool {
	if panebind.AgyPlanArgvConflict(argv) {
		return false
	}
	n.ensureLaunchersLoaded(ctx)
	if panebind.AgyPlanArgvConflict(strings.Fields(n.agyPaneLauncherQ(launcher, localShellQuote))) {
		return false
	}
	if l, ok := n.managedLauncher(launcher); ok {
		return !panebind.AgyPlanArgvConflict(l.Args) && !n.agyCanonicalShellOverridden(ctx)
	}
	if launcher == "" || launcher == agyAgent || strings.HasPrefix(launcher, agyProfilePrefix) {
		return n.cachedScriptLauncher(launcher) == "" && !n.agyCanonicalShellOverridden(ctx)
	}
	return false
}

// codexReadonlyArgs constrains a terminal Codex without changing other modes or the launcher's own arguments.
func (n *Node) codexReadonlyArgs(launcher string, argv []string, mode string) ([]string, error) {
	if !codexModeIsReadOnly(mode) {
		return argv, nil
	}
	if l, ok := n.managedLauncher(launcher); ok {
		// Managed arguments are prepended later by `personad launch`; checking its wrapper argv alone misses them.
		if codexReadonlyConflict(l.Args) {
			return nil, n.codexReadonlyRefusal(launcher)
		}
	}
	if codexReadonlyConflict(argv) {
		return nil, n.codexReadonlyRefusal(launcher)
	}
	if path := n.cachedScriptLauncher(launcher); len(argv) > 0 && path != "" && argv[0] == path && codexPathReadonlyUnsupported(path) {
		return nil, n.codexReadonlyRefusal(launcher)
	}
	// Codex 0.167 no longer accepts the thread API's legacy "untrusted" CLI policy.
	// "never" disallows approval-based escalation out of the read-only sandbox.
	return append(slices.Clone(argv), codexCapabilitySpecFor(codexCapReadOnly).cliReadOnlyArgs()...), nil
}

// codexReadonlyRefusal lists alternatives whose discovered arguments can accept the same read-only constraint.
func (n *Node) codexReadonlyRefusal(launcher string) error {
	launcherCache.Lock()
	discovered := maps.Clone(launcherCache.codex)
	launcherCache.Unlock()
	var names []string
	plain := false
	for name, argv := range discovered {
		if name == launcher || len(argv) == 0 || codexReadonlyConflict(argv) {
			continue
		}
		if l, ok := n.managedLauncher(name); ok && (l.Withheld || l.AgentType() != "codex" || codexReadonlyConflict(l.Args)) {
			continue
		}
		if path := n.cachedScriptLauncher(name); path != "" && argv[0] == path && codexPathReadonlyUnsupported(path) {
			continue
		}
		if name == "codex" {
			plain = true
		} else {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	if plain {
		names = append([]string{"codex"}, names...)
	}
	if len(names) == 0 {
		return readonlyStartUnsupported()
	}
	return refusal("readonly_unsupported", i18n.T(i18n.Default, "rpc-errors.readonly_unsupported"),
		map[string]any{"launchers": strings.Join(names, ",")})
}

// withManagedCodexReadonly reports managed conflicts from the node's catalog without pulling credentials.
func (n *Node) withManagedCodexReadonly(list []proto.Launcher) []proto.Launcher {
	n.managed.mu.Lock()
	defer n.managed.mu.Unlock()
	var blocked []string
	for name, l := range n.managed.byID {
		if l.AgentType() == "codex" && codexReadonlyConflict(l.Args) {
			blocked = append(blocked, name)
		}
	}
	if len(blocked) == 0 {
		return list
	}
	list = slices.Clone(list)
	slices.Sort(blocked)
	for _, name := range blocked {
		if i := slices.IndexFunc(list, func(l proto.Launcher) bool { return l.Name == name }); i >= 0 {
			list[i].ReadonlyUnsupported = true
		} else {
			list = append(list, proto.Launcher{Name: name, Source: "persona", Agent: "codex", ReadonlyUnsupported: true})
		}
	}
	return list
}

func codexReadonlyConflict(argv []string) bool {
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		flag, _, hasValue := strings.Cut(arg, "=")
		switch flag {
		case "--full-auto", "--dangerously-bypass-approvals-and-sandbox", "--yolo", "--approve-for-me":
			return true // These presets grant writes or bypass the sandbox, conflicting with read-only execution.
		case "--sandbox", "--ask-for-approval":
			return true // Do not guess precedence or replace a launcher's explicit permission choice.
		case "--":
			return true // Subsequent injected options would be interpreted as prompt text, not permission flags.
		case "-c", "--config":
			val := ""
			if hasValue {
				_, val, _ = strings.Cut(arg, "=")
			} else if i+1 < len(argv) {
				i++
				val = argv[i]
			}
			key, _, _ := strings.Cut(val, "=")
			key = strings.TrimSpace(key)
			if key == "sandbox_mode" || key == "default_permissions" || key == "approval_policy" || strings.HasPrefix(key, "permissions.") {
				return true // Do not replace a launcher's explicit -c permission or sandbox override.
			}
		case "-m", "--model", "-p", "--profile", "-i", "--image", "-C", "--cd",
			"--remote", "--remote-auth-token-env", "--local-provider", "--enable", "--disable", "--add-dir":
			if !hasValue {
				i++ // An option's value is not another permission flag.
			}
		default:
			if strings.HasPrefix(arg, "-s") || strings.HasPrefix(arg, "-a") {
				return true // Short permission flags also accept attached values, including -s=value and -avalue.
			}
		}
	}
	return false
}
