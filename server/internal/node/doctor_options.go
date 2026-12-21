package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/machineops/doctor"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// DefaultDoctorOptions is this machine's: the same places the node itself uses,
// without creating or moving any. The pure diagnostic core is
// machineops/doctor; this root builder binds the node-owned generators, probes
// and LaunchAgent machinery through narrow ports.
func DefaultDoctorOptions() (doctor.Options, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return doctor.Options{}, err
	}
	dir := identity.DataDir(home)
	// The node's own spelling of this program (selfprogram.go): the generated files name it, and another one would
	// read as stale here and --fix would write them back the other way. On split-binary installs where persona-node
	// serves the node while the user invokes `personad node doctor`, resolve the active node program so doctor checks
	// and fixes against persona-node rather than fighting it.
	_, bin, err := selfProgram(home, dir)
	if err != nil {
		return doctor.Options{}, err
	}
	nodeSock := nodeclient.SocketPath()
	bin = nodeProgramForDir(context.Background(), nodeSock, home, dir, bin)
	opts := doctor.Options{
		Dir: dir, Bin: bin,
		NodeSock: nodeSock, RuntimeSock: RuntimeSocketPath(), HerdrSock: herdr.SocketPath(),
		ClaudeConfigDir: claudeDirOf(home), ClaudeVersion: claudeVersion, ClaudeProbe: claudeProbe,
		Orca:          doctorOrca,
		SessionRoutes: sessionRoutesCheckFromNode(nodeSock),
		CodexHooks:    codexHooksCheckFromNode(nodeSock, home),
		CodexHooksFix: codexHooksFixFor(home, dir, bin),
		ClaudePlugin:  doctorClaudePlugin,
	}
	if an := (&Node{home: home, dir: dir, bin: bin}); an.agyInstalled() {
		opts.AgyHooksFile = an.agyHooksFile()
	}
	withLaunchd(&opts, home)
	// Under the node's agent (a claude the node started runs the doctor) a reload would stop the doctor too: under
	// either label, today's or the one a Mac set up before the rename keeps.
	opts.InsideNode = isNodeLaunchdLabel(os.Getenv("XPC_SERVICE_NAME"))
	if runtime.GOOS != "windows" {
		opts.Preflight = preflightFromNode(opts.NodeSock, home, opts.ClaudeConfigDir)
	}
	bindDoctorPorts(&opts)
	return opts, nil
}

// bindDoctorPorts wires the node-owned machinery into the diagnostic core's
// narrow ports. Both the standalone CLI and the in-node RPC options use it.
func bindDoctorPorts(opts *doctor.Options) {
	opts.GenerateFiles = func(bin, dir string, legacy bool) ([]doctor.GeneratedFile, error) {
		files, err := generatedFiles(bin, dir, legacy)
		out := make([]doctor.GeneratedFile, len(files))
		for i, f := range files {
			out[i] = doctor.GeneratedFile{Group: f.Group, Rel: f.Rel, Content: f.Content}
		}
		return out, err
	}
	opts.AlternateMCP = func(bin, dir string) (doctor.GeneratedFile, error) {
		f, err := agentMCPGeneratedFile(bin, dir, false)
		return doctor.GeneratedFile{Group: f.Group, Rel: f.Rel, Content: f.Content}, err
	}
	opts.WriteFiles = func(dir string, files []doctor.GeneratedFile) error {
		root := make([]generatedFile, len(files))
		for i, f := range files {
			root[i] = generatedFile{Group: f.Group, Rel: f.Rel, Content: f.Content}
		}
		return writeGeneratedFiles(dir, root)
	}
	opts.ExtensionOwner = extensionHookOwner
	opts.SandboxOn = agentSandboxOn
	opts.SandboxProbe = agentSandboxProbe
	opts.ReadSandboxStatus = sandboxStatusPort
	opts.CheckAgyHooks = func(o doctor.Options) doctor.Check { return checkAgyHooks(o) }
	opts.FixAgyHooks = fixAgyHooks
	opts.LaunchdDomain = launchdDomain
	opts.LaunchAgentCheck = func(ctx context.Context, o doctor.Options) doctor.Check {
		return checkLaunchAgent(inspectLaunchAgent(ctx, o), o)
	}
	opts.FixLaunchAgent = func(ctx context.Context, o doctor.Options) (bool, bool, string, error) {
		a := inspectLaunchAgent(ctx, o)
		wrote, reloaded, err := fixLaunchAgent(ctx, o, a)
		return wrote, reloaded, a.logPath, err
	}
	opts.WaitForRestart = func(ctx context.Context, o doctor.Options, before doctor.Report) []string {
		return waitForRestart(ctx, o, before)
	}
}

// ensureDoctorPorts fills only the ports a test or direct caller left nil, so a
// bare DoctorOptions still runs against the node's real generator and probes.
func ensureDoctorPorts(opts *doctor.Options) {
	if opts.GenerateFiles == nil {
		opts.GenerateFiles = func(bin, dir string, legacy bool) ([]doctor.GeneratedFile, error) {
			files, err := generatedFiles(bin, dir, legacy)
			out := make([]doctor.GeneratedFile, len(files))
			for i, f := range files {
				out[i] = doctor.GeneratedFile{Group: f.Group, Rel: f.Rel, Content: f.Content}
			}
			return out, err
		}
	}
	if opts.AlternateMCP == nil {
		opts.AlternateMCP = func(bin, dir string) (doctor.GeneratedFile, error) {
			f, err := agentMCPGeneratedFile(bin, dir, false)
			return doctor.GeneratedFile{Group: f.Group, Rel: f.Rel, Content: f.Content}, err
		}
	}
	if opts.WriteFiles == nil {
		opts.WriteFiles = func(dir string, files []doctor.GeneratedFile) error {
			root := make([]generatedFile, len(files))
			for i, f := range files {
				root[i] = generatedFile{Group: f.Group, Rel: f.Rel, Content: f.Content}
			}
			return writeGeneratedFiles(dir, root)
		}
	}
	if opts.ExtensionOwner == nil {
		opts.ExtensionOwner = extensionHookOwner
	}
	if opts.SandboxOn == nil {
		opts.SandboxOn = agentSandboxOn
	}
	if opts.SandboxProbe == nil {
		opts.SandboxProbe = agentSandboxProbe
	}
	if opts.ReadSandboxStatus == nil {
		opts.ReadSandboxStatus = sandboxStatusPort
	}
	if opts.CheckAgyHooks == nil {
		opts.CheckAgyHooks = func(o doctor.Options) doctor.Check { return checkAgyHooks(o) }
	}
	if opts.FixAgyHooks == nil {
		opts.FixAgyHooks = fixAgyHooks
	}
	if opts.LaunchdDomain == nil {
		opts.LaunchdDomain = launchdDomain
	}
	if opts.LaunchAgentCheck == nil {
		opts.LaunchAgentCheck = func(ctx context.Context, o doctor.Options) doctor.Check {
			return checkLaunchAgent(inspectLaunchAgent(ctx, o), o)
		}
	}
	if opts.FixLaunchAgent == nil {
		opts.FixLaunchAgent = func(ctx context.Context, o doctor.Options) (bool, bool, string, error) {
			a := inspectLaunchAgent(ctx, o)
			wrote, reloaded, err := fixLaunchAgent(ctx, o, a)
			return wrote, reloaded, a.logPath, err
		}
	}
	if opts.WaitForRestart == nil {
		opts.WaitForRestart = func(ctx context.Context, o doctor.Options, before doctor.Report) []string {
			return waitForRestart(ctx, o, before)
		}
	}
}

// doctorOrca is what this machine has of Orca, for the doctor: node.info's row (orcaEngine).
func doctorOrca(ctx context.Context) proto.Engine { return orcaEngine(ctx, orcaClient()) }

type nodeSockPing struct {
	OK      bool   `json:"ok"`
	Program string `json:"program"`
	Bin     string `json:"bin"`
}

func pingNodeSocket(ctx context.Context, nodeSock string) (nodeSockPing, bool) {
	if nodeSock == "" {
		return nodeSockPing{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, doctorDialTimeout)
	defer cancel()
	line, err := nodeclient.DialAt(ctx, nodeSock, sockRequest{Kind: "ping"})
	if err != nil {
		return nodeSockPing{}, false
	}
	var pong nodeSockPing
	if json.Unmarshal(line, &pong) != nil || !pong.OK {
		return nodeSockPing{}, false
	}
	return pong, true
}

func splitProgramsDisabled() bool {
	return strings.TrimSpace(identity.Getenv("PERSONA_SPLIT_PROGRAMS")) == "0"
}

func execName(program string) string {
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(program), ".exe") {
		return program + ".exe"
	}
	return program
}

func isExecutableFileInfo(st os.FileInfo) bool {
	return st != nil && st.Mode().IsRegular() && (runtime.GOOS == "windows" || st.Mode().Perm()&0o111 != 0)
}

func isRunnableRegularFile(path string) bool {
	if path == "" {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && isExecutableFileInfo(st)
}

func isDaemonProgram(bin string) bool {
	if bin == "" {
		return false
	}
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(bin)), ".exe")
	return name == nodeproto.ProgramPersonad || name == compat.DaemonBinary
}

func siblingNodeProgram(home, dir, selfBin, program string) string {
	name := execName(program)
	var candidates []string
	if dir != "" {
		candidates = append(candidates, filepath.Join(dir, "bin", name))
	}
	if selfBin != "" {
		candidates = append(candidates, filepath.Join(filepath.Dir(selfBin), name))
	}
	for _, candidate := range candidates {
		if isRunnableRegularFile(candidate) {
			return agentProgram(candidate, home, dir)
		}
	}
	return ""
}

// nodeProgramForDir resolves the executable path that owns the node's generated config on this machine.
func nodeProgramForDir(ctx context.Context, nodeSock, home, dir, selfBin string) string {
	if pong, ok := pingNodeSocket(ctx, nodeSock); ok {
		if pong.Bin != "" && filepath.IsAbs(pong.Bin) && isRunnableRegularFile(pong.Bin) {
			return pong.Bin
		}
		switch pong.Program {
		case nodeproto.ProgramPersonaNode:
			if sibling := siblingNodeProgram(home, dir, selfBin, nodeproto.ProgramPersonaNode); sibling != "" {
				return sibling
			}
		case nodeproto.ProgramPersonad:
			return selfBin
		}
	}
	if !splitProgramsDisabled() && isDaemonProgram(selfBin) {
		if sibling := siblingNodeProgram(home, dir, selfBin, nodeproto.ProgramPersonaNode); sibling != "" {
			return sibling
		}
	}
	return selfBin
}

// withLaunchd configures the resident node and legacy Antigravity LaunchAgent checks on a Mac only.
func withLaunchd(o *DoctorOptions, home string) {
	if runtime.GOOS != "darwin" {
		return
	}
	o.LegacyAgyLaunchAgentsDir = filepath.Join(home, "Library", "LaunchAgents")
	// launchctl is asked only when both labels have a plist; bounded, as everything else here.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	withLaunchAgent(o, ctx, home, launchdDomain(), os.Getenv("XPC_SERVICE_NAME"), runLaunchctl)
}

// withLaunchAgent points the check at the agent pickNodeLaunchdLabel picks in domain, asking launchctl.
func withLaunchAgent(o *DoctorOptions, ctx context.Context, home, domain, self string,
	launchctl func(context.Context, ...string) (string, error)) {
	label := pickNodeLaunchdLabel(ctx, home, domain, self, launchctl)
	o.LaunchdTarget, o.Launchctl = domain+"/"+label, launchctl
	if isSMAppServiceNodeLabel(label) {
		o.LaunchAgent = label
		return
	}
	o.LaunchAgent = NodeLaunchAgentPath(home, label)
}
