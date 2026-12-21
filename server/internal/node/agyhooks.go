package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// Persona's report-only hooks and scoped Agent MCP server serve Agents using Antigravity in any terminal engine (#22019, #35774).
// The versioned native plugin owns its files; other global hook groups and MCP configs are left alone.
const (
	agyHooksGroup     = runtimeextras.AgyHooksGroup
	agyPluginManifest = runtimeextras.AgyPluginManifest
)

func agyPluginFile(path, name string) string { return runtimeextras.AgyPluginFile(path, name) }

// agyHookTimeout is agy's limit for a Persona entry (seconds); the hook gives up sooner (nodeclient.RunAgyHook).
const agyHookTimeout = 5

// agyHooksOffFile, in the node's directory, says the person removed the entries and the node must not put them back.
const agyHooksOffFile = "agy-hooks.off"

// agyHooksFile is agy's global hooks file: <agy config>/hooks.json beside the data directory
// (~/.gemini/antigravity-cli and ~/.gemini/config by default; the companion's plugins sit there too).
func (n *Node) agyHooksFile() string {
	return filepath.Join(filepath.Dir(n.agyDataRoot()), "config", "hooks.json")
}

// agyInstalled says agy is on this computer: its data directory or config directory is there, or the program is found.
func (n *Node) agyInstalled() bool {
	for _, d := range []string{n.agyDataRoot(), filepath.Dir(n.agyHooksFile())} {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return true
		}
	}
	_, err := exec.LookPath("agy")
	return err == nil
}

// agyHookCommand is the command of one entry: this binary in report-only mode, with the node's directory named when
// it is not the default (agy runs the hook with the terminal's environment, which has no PERSONA_HOME).
func agyHookCommand(bin, dir, home, event string) string {
	cmd := shellQuote(bin) + " hook "
	if dir != "" && dir != identity.DataDir(home) {
		cmd += nodeclient.HomeFlag + " " + shellQuote(dir) + " "
	}
	return cmd + nodeclient.AgyFlag + " " + event
}

func stableAgyHookBin(bin, home string) string {
	return stableAgyHookBinIn(bin, "", home)
}

func stableAgyHookBinIn(bin, dir, home string) string {
	baseDir := dir
	if baseDir == "" {
		baseDir = filepath.Join(home, ".persona")
	}
	stable := filepath.Join(baseDir, "bin", execName(nodeproto.ProgramPersonaNode))
	st, err := os.Stat(stable)
	if err != nil || !isExecutableFileInfo(st) {
		return bin
	}
	if bin == "" {
		return stable
	}
	current, err := os.Stat(bin)
	if err != nil {
		return bin
	}
	if os.SameFile(st, current) {
		return stable
	}
	// On split-binary installs, personad and persona-node are distinct regular executables in the same bin directory.
	// Resolve sibling personad to persona-node so doctor and agy-hooks match what the running persona-node writes.
	if !splitProgramsDisabled() && isDaemonProgram(bin) {
		dirA, errA := os.Stat(filepath.Dir(bin))
		dirB, errB := os.Stat(filepath.Dir(stable))
		if errA == nil && errB == nil && os.SameFile(dirA, dirB) {
			return stable
		}
	}
	return bin
}

func agyHooksWanted(bin, dir, home string) (json.RawMessage, error) {
	bin = stableAgyHookBinIn(bin, dir, home)
	return runtimeextras.AgyHooksWanted(func(ev string) string { return agyHookCommand(bin, dir, home, ev) }, agyHookTimeout)
}

func installAgyHooks(path string, want json.RawMessage) (bool, error) {
	return runtimeextras.InstallAgyHooks(path, want)
}

func uninstallAgyHooks(path string) (bool, error) {
	return runtimeextras.UninstallAgyHooks(path)
}

func agyHooksState(path string, want json.RawMessage) (string, error) {
	return runtimeextras.AgyHooksState(path, want)
}

func (n *Node) agyHooksOptedOut() bool {
	_, err := os.Stat(filepath.Join(n.dir, agyHooksOffFile))
	return err == nil
}

// ensureAgyHooks puts Persona's entries into agy's hooks file when agy is here and the person has not removed them.
func (n *Node) ensureAgyHooks() {
	if !n.agyInstalled() {
		return
	}
	n.ensureAgyHooksForLaunch()
	runtimeextras.SweepStaleAgyMCPAliasDirsFor(n.sessionScope == nil && n.home != "", n.agyDataRoot(), n.logf)
}

func agyAgentMCPWanted(bin, dir, home string) (json.RawMessage, error) {
	return runtimeextras.AgyAgentMCPWanted(stableAgyHookBinIn(bin, dir, home), dir, identity.DataDir(home))
}

func (n *Node) isPersonaOwnedAgyPane(pane string) bool {
	if n == nil || pane == "" {
		return false
	}
	if sid := n.paneCaller(pane); sid != "" && n.state != nil && n.state.ownsLaunch(sid) {
		if a, ok := n.agent(sid); !ok || a.Agent == agyAgent {
			return true
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agentTerms[pane] != "" || n.herdrTabMarks[pane].id != "" {
		return true
	}
	for _, list := range n.hostAgents {
		for _, p := range list {
			if p.PaneID == pane && n.personaTabLocked(p) != "" && (p.Agent == "" || p.Agent == agyAgent) {
				return true
			}
		}
	}
	return false
}

func (n *Node) authorizeAgyAgentMCP(c net.Conn, peerLine []int, req sockRequest, isDesktop bool) bool {
	if n == nil {
		return false
	}
	inRuntime := n.runtimes != nil && func() bool { h, i := n.runtimes.localIn(peerLine); return h != nil && i > 0 }()
	isAsst := c != nil && func() bool { _, ok := n.assistantCaller(c); return ok }()
	return runtimeextras.AuthorizeAgyAgentMCP(
		runtimeextras.NewAgyAgentAuth(req.Pane, isDesktop, req.Assistant, req.Guest, inRuntime, isAsst).
			WithLineage(peerLine, paneEnvOfPID, n.enginePaneRefs).
			WithOwnedPane(n.isPersonaOwnedAgyPane),
	)
}

// ensureAgyHooksForLaunch ensures Persona's entries are in agy's plugin before Persona starts or resumes an agy Agent (#13950, #35774).
func (n *Node) ensureAgyHooksForLaunch() {
	if n.sessionScope != nil || n.dir == "" || n.bin == "" || n.agyHooksOptedOut() {
		return
	}
	want, err := agyHooksWanted(n.bin, n.dir, n.home)
	if err != nil {
		return
	}
	wantMCP, _ := agyAgentMCPWanted(n.bin, n.dir, n.home)
	path := n.agyHooksFile()
	hc, mc, he, me := runtimeextras.ReconcileAgyPlugin(path, want, wantMCP)
	if he != nil {
		n.logf("agy hooks (%s): %v", path, he)
	} else if hc {
		n.logf("agy hooks installed in %s", path)
	}
	if me != nil {
		n.logf("agy agent mcp (%s): %v", agyPluginFile(path, "mcp_config.json"), me)
	} else if mc {
		n.logf("agy agent mcp installed in %s", agyPluginFile(path, "mcp_config.json"))
	}
}

// AgyHooksCommand is `personad node agy-hooks [status|install|uninstall]`: the entries in agy's hooks file. uninstall
// removes them and keeps the node from putting them back (agyHooksOffFile); install undoes that.
func AgyHooksCommand(args []string, out interface{ Write([]byte) (int, error) }) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := identity.DataDir(home)
	_, bin, err := selfProgram(home, dir)
	if err != nil {
		return err
	}
	bin = nodeProgramForDir(context.Background(), nodeclient.SocketPath(), home, dir, bin)
	n := &Node{home: home, dir: dir, bin: bin}
	path := n.agyHooksFile()
	say := func(format string, a ...any) { fmt.Fprintf(out, format+"\n", a...) }
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
	}
	if len(args) > 1 {
		return errors.New("usage: personad node agy-hooks [status|install|uninstall]")
	}
	switch sub {
	case "status":
		want, err := agyHooksWanted(bin, dir, home)
		if err != nil {
			return err
		}
		wantMCP, _ := agyAgentMCPWanted(bin, dir, home)
		st, err := runtimeextras.AgyPluginState(path, want, wantMCP)
		if err != nil {
			return err
		}
		say("agy-hooks: %s (%s)", st, path)
	case "install":
		_ = os.Remove(filepath.Join(dir, agyHooksOffFile))
		want, err := agyHooksWanted(bin, dir, home)
		if err != nil {
			return err
		}
		wantMCP, _ := agyAgentMCPWanted(bin, dir, home)
		if _, _, he, me := runtimeextras.ReconcileAgyPlugin(path, want, wantMCP); he != nil {
			return he
		} else if me != nil {
			return me
		}
		say("agy-hooks: installed in %s", path)
	case "uninstall":
		if err := os.WriteFile(filepath.Join(dir, agyHooksOffFile), nil, 0o600); err != nil {
			return err
		}
		changed, err := uninstallAgyHooks(path)
		if err != nil {
			return err
		}
		say("agy-hooks: %s (%s)", map[bool]string{true: "removed", false: "not installed"}[changed], path)
	default:
		return errors.New("usage: personad node agy-hooks [status|install|uninstall]")
	}
	return nil
}

// agyHookReport is what a pane's last agy hook said.
type agyHookReport struct {
	conversation    string
	path            string
	event           string
	at              time.Time
	promptDigest    string
	invocationSteps int
	settled         bool
	// toolReports counts this conversation's PostToolUse reports: each is a step that just landed, and the list is
	// rebuilt so the row's activity follows it without any polling of the node's own (#26900).
	toolReports  int
	loopbackAddr string
	pid          int
}

// agyReportBytes bounds one report's input; the fields are a few hundred bytes.
const agyReportBytes = 8 << 10

// pathUnder says path is inside dir (both made real via their deepest existing ancestor, so macOS /var vs /private/var
// or a symlinked data directory still matches when path's leaf file does not exist yet).
func pathUnder(dir, path string) bool {
	if dir == "" || path == "" {
		return false
	}
	real := func(p string) string {
		p = filepath.Clean(p)
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		cur := p
		var tail []string
		for {
			parent := filepath.Dir(cur)
			if parent == cur {
				return p
			}
			tail = append(tail, filepath.Base(cur))
			cur = parent
			if r, err := filepath.EvalSymlinks(cur); err == nil {
				slices.Reverse(tail)
				return filepath.Join(append([]string{r}, tail...)...)
			}
		}
	}
	d, p := real(dir), real(path)
	rel, err := filepath.Rel(d, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// agyHookClearedLocked checks whether conversation (or extraParent) is excluded by session.clear on pane,
// temporarily dropping n.mu only to probe unchecked cleared parents' subagent chains. Returns with n.mu held.
func (n *Node) agyHookClearedLocked(pane, conversation, extraParent string, checked *map[string]bool) bool {
	for {
		if n.agyIsClearedLocked(pane, conversation) || (extraParent != "" && n.agyIsClearedLocked(pane, extraParent)) {
			return true
		}
		var unchecked map[string]bool
		for parent := range n.agyCleared[pane] {
			if !(*checked)[parent] {
				if unchecked == nil {
					unchecked = map[string]bool{}
				}
				unchecked[parent] = true
			}
		}
		if len(unchecked) == 0 {
			return false
		}
		n.mu.Unlock()
		sub := n.agyBindEnv(n.agyRootKnownFor).IsSubagentOfCleared(conversation, unchecked)
		if sub {
			n.mu.Lock()
			return true
		}
		if *checked == nil {
			*checked = map[string]bool{}
		}
		for parent := range unchecked {
			(*checked)[parent] = true
		}
		n.mu.Lock()
	}
}

// agyHookKind handles an agy.hook request: it records which conversation the pane is in. A report without a pane or a
// conversation id, or whose transcript is outside agy's data directory, is dropped.
func (n *Node) agyHookKind(req sockRequest) map[string]any {
	var rep nodeclient.AgyReport
	if len(req.Input) > agyReportBytes || json.Unmarshal(req.Input, &rep) != nil || req.Pane == "" {
		return map[string]any{"ok": false}
	}
	identity, ok := nodeclient.ParseAgyReport(rep.Event, agyReportInput(rep))
	if !ok || !n.agyValidTranscriptPath(req.Pane, identity.TranscriptPath) {
		return map[string]any{"ok": false}
	}
	var checked map[string]bool
	n.mu.Lock()
	if n.agyHookClearedLocked(req.Pane, identity.Conversation, "", &checked) {
		n.mu.Unlock()
		return map[string]any{"ok": true}
	}
	prevAtProbe := n.agyReports[req.Pane].conversation
	boundAtProbe := n.agyBound[req.Pane].conversation
	n.mu.Unlock()

	probe := n.agyBindEnv(n.agyRootKnownFor).InspectHookSubagent(identity.Conversation, boundAtProbe, prevAtProbe)

	n.mu.Lock()
	if n.agyHookClearedLocked(req.Pane, identity.Conversation, probe.Parent(), &checked) {
		n.mu.Unlock()
		return map[string]any{"ok": true}
	}
	if n.agyReports == nil {
		n.agyReports = map[string]agyHookReport{}
	}
	prev := n.agyReports[req.Pane]
	switch act, parent := panebind.DecideSubagentHook(probe, identity.Conversation, prev.conversation, prevAtProbe); act {
	case panebind.HookDrop:
		n.mu.Unlock()
		return map[string]any{"ok": true}
	case panebind.HookSeedParent:
		next := agyHookReport{
			conversation: parent, event: "PostToolUse", at: time.Now(),
			loopbackAddr: prev.loopbackAddr, pid: prev.pid,
		}
		if addr := nodeclient.AgyLoopbackAddr(rep.LoopbackAddr); addr != "" {
			next.loopbackAddr = addr
		}
		if rep.PID > 0 {
			next.pid = rep.PID
		}
		n.agyReports[req.Pane] = next
		n.mu.Unlock()
		if sig, ok := n.watcherSignal(host.ParsePane(req.Pane).Kind); ok {
			sig.Poke(false)
		}
		return map[string]any{"ok": true}
	}
	next := agyHookReport{conversation: identity.Conversation, path: identity.TranscriptPath, event: identity.Event, at: time.Now(),
		promptDigest: rep.PromptDigest}
	if next.conversation == prev.conversation {
		next.loopbackAddr, next.pid = prev.loopbackAddr, prev.pid
	}
	if addr := nodeclient.AgyLoopbackAddr(rep.LoopbackAddr); addr != "" {
		next.loopbackAddr = addr
	}
	if rep.PID > 0 {
		next.pid = rep.PID
	}
	if next.event == "PostToolUse" && next.conversation == prev.conversation {
		next.path, next.event, next.promptDigest = prev.path, prev.event, prev.promptDigest
		next.invocationSteps, next.settled = prev.invocationSteps, prev.settled
		next.toolReports = prev.toolReports + 1
	} else if next.event == "PreInvocation" {
		next.invocationSteps = rep.InvocationSteps
	} else if next.conversation == prev.conversation && next.promptDigest != "" && next.promptDigest == prev.promptDigest {
		// Stop carries no step count. Keep the current invocation's position so a later repetition of the same
		// prompt cannot inherit this completion.
		next.invocationSteps, next.settled = prev.invocationSteps, rep.Settled
		next.toolReports = prev.toolReports
	}
	n.agyReports[req.Pane] = next
	n.mu.Unlock()
	if prev.conversation != next.conversation || prev.event != next.event || prev.promptDigest != next.promptDigest ||
		prev.invocationSteps != next.invocationSteps || prev.settled != next.settled || prev.toolReports != next.toolReports {
		if sig, ok := n.watcherSignal(host.ParsePane(req.Pane).Kind); ok {
			sig.Poke(false)
		}
	}
	return map[string]any{"ok": true}
}

// agyReportInput is a report in the shape of agy's own hook input, so the node parses it with the hook's parser.
func agyReportInput(rep nodeclient.AgyReport) []byte {
	b, _ := json.Marshal(map[string]string{"conversationId": rep.Conversation, "transcriptPath": rep.TranscriptPath})
	return b
}

// agyReportGrace is how long a report may wait for its pane to show up in an engine's list (the hook can be quicker
// than the next snapshot) before it is dropped as the report of a pane that is gone.
const agyReportGrace = 15 * time.Second

// agyRowOfPane is the row of pane in m, if there is one.
func agyRowOfPane(m map[string]host.Agent, pane string) (host.Agent, bool) {
	for _, a := range m {
		if a.PaneID == pane {
			return a, true
		}
	}
	return host.Agent{}, false
}

const agyHooksCheck = "agy-hooks"

// checkAgyHooks is the doctor's line for Persona's entries in agy's hooks file: installed, missing, or stale (they
// run a program that is not this one). Missing is a warning, not a failure: agy panes then show chat history only
// through herdr's own integration. A node that was told to leave them out (agyHooksOffFile) is fine.
func checkAgyHooks(opts DoctorOptions) DoctorCheck {
	c := DoctorCheck{Name: agyHooksCheck, Items: []string{}}
	home, _ := os.UserHomeDir()
	want, err := agyHooksWanted(opts.Bin, opts.Dir, home)
	if err != nil {
		c.Status, c.Detail = DoctorWarn, err.Error()
		return c
	}
	wantMCP, _ := agyAgentMCPWanted(opts.Bin, opts.Dir, home)
	st, err := runtimeextras.AgyPluginState(opts.AgyHooksFile, want, wantMCP)
	if err != nil {
		c.Status, c.Detail = DoctorWarn, i18n.T(opts.Lang, "node-doctor.agy_hooks_unreadable", i18n.Args{"error": shorten(err.Error(), 60)})
		return c
	}
	switch st {
	case "installed":
		c.Status, c.Detail = DoctorOK, i18n.T(opts.Lang, "node-doctor.agy_hooks_installed")
	case "stale":
		c.Status = DoctorWarn
		c.Detail = i18n.T(opts.Lang, "node-doctor.agy_hooks_stale")
		c.Hint = i18n.T(opts.Lang, "node-doctor.agy_hooks_hint")
	default:
		if _, off := os.Stat(filepath.Join(opts.Dir, agyHooksOffFile)); off == nil {
			c.Status, c.Detail = DoctorOK, i18n.T(opts.Lang, "node-doctor.agy_hooks_off")
			return c
		}
		c.Status = DoctorWarn
		c.Detail = i18n.T(opts.Lang, "node-doctor.agy_hooks_missing")
		c.Hint = i18n.T(opts.Lang, "node-doctor.agy_hooks_hint")
	}
	return c
}

// fixAgyHooks is --fix for the check above: writes the entries again when they are missing or stale, unless the person
// removed them or the check is running inside the node RPC (read-only). True when the file changed.
func fixAgyHooks(opts DoctorOptions) bool {
	if opts.AgyHooksFile == "" || opts.InsideNode {
		return false
	}
	if _, off := os.Stat(filepath.Join(opts.Dir, agyHooksOffFile)); off == nil {
		return false
	}
	home, _ := os.UserHomeDir()
	want, err := agyHooksWanted(opts.Bin, opts.Dir, home)
	if err != nil {
		return false
	}
	wantMCP, _ := agyAgentMCPWanted(opts.Bin, opts.Dir, home)
	hc, mc, _, _ := runtimeextras.ReconcileAgyPlugin(opts.AgyHooksFile, want, wantMCP)
	return hc || mc
}
