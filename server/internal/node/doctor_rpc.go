package node

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// The web machine page's "What this computer can do" card asks the node for the same report `personad node doctor` prints
// (docs/server/machines.md "Doctor: what this computer can do"). The checks run in this process, so the sockets are looked at by the node that owns them.
// node.doctor reads and nothing else; the only thing either method may write is what `--fix` writes
// (Persona's own generated files and Claude plugin), and only when the caller says fix. The LaunchAgent fix is
// the command line's alone (InsideNode).

// doctorOptions are the places this node looks at: the directory and program it writes its generated files for, the
// sockets it serves, and the user's Claude Code settings (read, never written).
func (n *Node) doctorOptions() DoctorOptions {
	if n.doctorAt != nil {
		return n.doctorAt()
	}
	contracts := n.hubSupportsPersonaContracts()
	opts := DoctorOptions{
		Dir: n.dir, Bin: n.bin,
		NodeSock: nodeclient.SocketPath(), RuntimeSock: RuntimeSocketPath(), HerdrSock: herdr.SocketPath(),
		ClaudeConfigDir: claudeDirOf(n.home), ClaudeVersion: claudeVersion, ClaudeProbe: claudeProbe,
		Orca:          doctorOrca,
		SessionRoutes: n.sessionRoutesCheckIn,
		CodexHooks:    n.codexHooksCheckIn,
		ClaudePlugin:  doctorClaudePluginReadOnly,
		// The in-node doctor shares the live hub-capability snapshot with Agent starts, so its mcp.json check and
		// --fix narrow or retain the same namespace set the starts use.
		MCPContracts: &contracts,
	}
	if n.agyInstalled() {
		opts.AgyHooksFile = n.agyHooksFile()
	}
	// Inspect the node's LaunchAgent, Antigravity hooks, and legacy Antigravity agents, leaving them unchanged inside the node.
	withLaunchd(&opts, n.home)
	opts.InsideNode = true
	if runtime.GOOS != "windows" {
		opts.Preflight = n.preflightIn
	}
	return opts
}

// node.doctor is the machine page's "What this computer can do": node doctor's report, read-only unless {"fix":true};
// node.doctor.fix takes the same path as `node doctor --fix`, for Persona's generated files and Claude plugin.
func init() {
	nodeRPC("node.doctor", func(n *Node, ctx context.Context, params json.RawMessage) (any, error) {
		return n.doctor(ctx, params, false)
	})
	nodeRPC("node.doctor.fix", func(n *Node, ctx context.Context, params json.RawMessage) (any, error) {
		return n.doctor(ctx, params, true)
	})
}

// doctor is node.doctor ({"fix": bool, "preflight": bool, "locale": string}) and node.doctor.fix (always fix). The
// report is DoctorReport as it is. Missing locale keeps the legacy zh-Hans wording for old hubs and machine readers.
// "preflight": false leaves the path-access check out: the assistant's readiness only wants Claude Code's version,
// asks every few minutes, and should neither wait for the reads nor make them each time.
func (n *Node) doctor(ctx context.Context, params json.RawMessage, fix bool) (any, error) {
	var a struct {
		Fix       bool   `json:"fix"`
		Preflight *bool  `json:"preflight"`
		Locale    string `json:"locale"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &a); err != nil {
			return nil, errors.New("bad node.doctor params")
		}
	}
	opts := n.doctorOptions()
	opts.Fix = fix || a.Fix
	opts.Lang = i18n.Resolve(a.Locale).Or(i18n.Default)
	if a.Preflight != nil && !*a.Preflight {
		opts.Preflight = nil
	}
	return RunDoctor(ctx, opts), nil
}
