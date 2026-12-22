package node

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// spaceMain is PERSONA_SPACE outside any space: the assistant's main conversations and the ones beside them.
const spaceMain = "main"

// assistantSpace is the space of the conversation an assistant process runs in, from its trusted directory (as
// healthdeny.go and the gate decide it): its slug (identity.SpaceHealth for a health space) or spaceMain.
func assistantSpace(cwd string) string {
	if s := identity.SpaceOf(cwd); s != "" {
		return s
	}
	return spaceMain
}

// assistantLarkEnv puts the skills in the assistant's directory (the user's from ~/.persona/skills, linked, the
// built-in ones and the plugins', assistantskills) and gives its process what its gated commands need: each gate's
// command on PATH (a wrapper running the skill's script, when the skill is there) and its env. A gate with Auth keeps
// its credentials in the node: its BaseEnv is this process's own address at the gate proxy, and neither its Secret
// nor what Auth puts on the requests is given (gateproxy.go, #1317); release takes the addresses back once the
// process is gone. session is the conversation the process was started for: the proxy tells the manager of the writes
// that went out under it. A process started in a space gets addresses that let a write through only once the
// phone confirmed it, whatever the rules allow (larkCheck holds the gated command to the same). Without a config from
// the hub the commands say their API is not reachable.
//
// The process also learns its conversation's space, PERSONA_SPACE (assistantSpace): every gated command reaches every
// space, and one meant for one space alone (the health space's) checks this instead of its working directory, which a
// `cd` in front of the command changes without a confirmation (#6003).
func (n *Node) assistantLarkEnv(cwd, session string) (env []string, release func()) {
	env, release, _ = n.assistantLarkEnvNamed(cwd, session)
	return env, release
}

// assistantLarkEnvNamed is assistantLarkEnv for a process that may start before its conversation has an id (a new Codex
// conversation gets it from its thread): name tells the id once it is known, and the addresses opened so far stand for it
// (nameAddr).
func (n *Node) assistantLarkEnvNamed(cwd, session string) (env []string, release func(), name func(session string)) {
	return n.assistantLarkEnvWithLease(cwd, session, false)
}

// assistantRuntimeEnv builds the generated command and environment snapshot for a local runtime's dedicated Assistant
// worker using session-scoped gate proxy leases. For an existing session (session != ""), each proxied or relayed gate
// idempotently reuses its (session, command) proxy address across turns, mode changes, forks, interrupt-only assistant
// closes, and same-instance reconnects until explicit runtime close, instance replacement, or disconnect past grace.
// For a new start (session == ""), fresh unnamed proxy addresses are opened; the caller must either bind them with
// bind(sessionID) once session.start succeeds or call release() if starting fails.
func (n *Node) assistantRuntimeEnv(cwd, session string) (env []string, release func(), bind func(session string)) {
	return n.assistantLarkEnvWithLease(cwd, session, true)
}

func (n *Node) assistantLarkEnvWithLease(cwd, session string, sessionScoped bool) (env []string, release func(), name func(session string)) {
	var released []func()
	release = func() {
		for _, f := range released {
			f()
		}
	}
	skills := filepath.Join(cwd, ".claude", "skills")
	if n.assistantDirectoryPrepared(cwd) {
		n.syncRuntimeSkillDir(cwd, skills)
	}
	bin := n.assistantBin(cwd)
	_ = os.MkdirAll(bin, 0o755)
	space := assistantSpace(cwd)
	inSpace := identity.SpaceOf(cwd) != ""
	remote := n.isRemoteRuntimeSession(session)
	gp := n.gates()
	if inSpace {
		gp.markSpace(session) // larkCheck decides the conversation's space by this, not by the directory a hook runs in
	}
	if remote {
		gp.markRemote(session)
	}
	var bases []string // the addresses opened for this process or pending start
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg := n.assistantLark(ctx)
	basePath := os.Getenv("PATH")
	if opGuardActive(n.dir) {
		_ = ensureOpGuard(n.dir)
		basePath = prependPathList(basePath, opGuardBinDir(n.dir))
	}
	path := bin + string(os.PathListSeparator) + basePath
	// Non-login shells may lack the CLI's install directory. Keep existing commands first.
	if cfg.CLI != nil {
		dir := filepath.Dir(n.larkCLIBin(cfg.CLI))
		if filepath.IsAbs(dir) && !slices.Contains(filepath.SplitList(path), dir) {
			path += string(os.PathListSeparator) + dir
		}
	}
	env = []string{"PATH=" + path, "PERSONA_ASSISTANT_BIN=" + bin,
		"PERSONA_SPACE=" + space}
	env = append(env, opGuardEnvList(n.dir)...)
	if kind := n.trackKind(cwd); kind != "" {
		env = append(env, trackKindEnv+"="+kind) // track_kind_env.go
	}
	if cats, known := n.processCategories(cwd, session); known {
		env = append(env, categoriesEnv+"="+cats) // categories_env.go
	}
	wrote := map[string]bool{}
	for _, g := range cfg.Gates {
		if !safeCommandName(g.Command) || g.Script == "" {
			continue
		}
		script := n.gateScript(cwd, &g)
		if script == "" {
			continue
		}
		wrapper := gateCommandWrapper(g, script)
		_ = os.WriteFile(filepath.Join(bin, g.Command), []byte(wrapper), 0o755)
		wrote[g.Command] = true
		held := map[string]bool{} // credentials the proxy adds: not for the assistant's process
		base := ""
		if g.Auth != nil && g.BaseEnv != "" {
			for _, s := range g.Secret {
				held[s] = true
			}
			for _, m := range nodekit.GateAuthRef.FindAllStringSubmatch(g.Auth.Value, -1) {
				held[m[1]] = true
			}
			if g.Relay && g.SocketEnv != "" {
				held[g.SocketEnv] = true // the manager's machine's socket: the proxy relays there (#12904)
			}
			if sessionScoped && session != "" {
				if b, err := gp.openSession(g.Command, session, inSpace, remote); err != nil {
					// Its credentials stay out all the same: without the base too, the command fails plainly.
					n.logger.Printf("assistant: %s: gate proxy: %v", g.Command, err)
					held[g.BaseEnv] = true
				} else {
					base = b
				}
			} else if b, done, err := gp.openIn(g.Command, session, inSpace, remote); err != nil {
				// Its credentials stay out all the same: without the base too, the command fails plainly.
				n.logger.Printf("assistant: %s: gate proxy: %v", g.Command, err)
				held[g.BaseEnv] = true
			} else {
				base, released, bases = b, append(released, done), append(bases, b)
			}
		}
		keys := make([]string, 0, len(g.Env))
		for k := range g.Env {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		wroteBase := false
		for _, k := range keys {
			if held[k] || !envName.MatchString(k) || compat.ReservedEnv(k) || k == "PATH" {
				continue
			}
			v := g.Env[k]
			if k == g.BaseEnv && base != "" {
				v, wroteBase = base, true
			}
			env = append(env, k+"="+v)
		}
		// The address is the process's way to the proxy even when the gate names no other environment of its own: it
		// must not stay out just because g.Env is empty or lacks g.BaseEnv (#13540).
		if base != "" && !wroteBase && !held[g.BaseEnv] && envName.MatchString(g.BaseEnv) && !compat.ReservedEnv(g.BaseEnv) && g.BaseEnv != "PATH" {
			env = append(env, g.BaseEnv+"="+base)
		}
	}
	// A gate gone (the plugin switched off, the skill removed): its command goes too.
	if ents, err := os.ReadDir(bin); err == nil {
		for _, e := range ents {
			if wrote[e.Name()] {
				continue
			}
			p := filepath.Join(bin, e.Name())
			if e.Name() == "lark-cli" {
				if e.Type().IsRegular() {
					removeLarkCLIWrapper(p)
				}
				continue
			}
			if b, err := os.ReadFile(p); err == nil && (strings.Contains(string(b), gateWrapperMark) || strings.Contains(string(b), legacyWrapperMark)) {
				_ = os.Remove(p)
			}
		}
	}
	if cfg.CLI != nil && cfg.CLI.Profile != "" {
		env = append(env, larkProfileEnvName+"="+cfg.CLI.Profile)
	}
	name = func(id string) {
		if id == "" {
			return
		}
		isRemote := remote || n.isRemoteRuntimeSession(id)
		for _, b := range bases {
			if sessionScoped {
				gp.bindSessionAddr(b, id, inSpace, isRemote)
			} else {
				gp.nameAddr(b, id, isRemote)
			}
		}
		if inSpace {
			gp.markSpace(id)
		}
		if isRemote {
			gp.markRemote(id)
		}
	}
	return env, release, name
}

// Only the two historical Persona headers identify a managed lark-cli script.
func removeLarkCLIWrapper(path string) { larkgate.RemoveLegacyLarkCLIWrapper(path) }

// gateWrapperMark / legacyWrapperMark are defined with the shared wrapper rules
// in larkgate_usage.go (W10-1d2) and re-exported from internal/node/larkgate.

var envName = lazyre.New(`^[A-Z_][A-Z0-9_]*$`)

// safeCommandName: a plain file name for a command on PATH.
func safeCommandName(s string) bool { return larkgate.SafeCommandName(s) }
