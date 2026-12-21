package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// Model and thinking effort of a Codex on the terminal route, from the phone (#12572,
// docs/integrations/codex.md "On the terminal route"). A Codex in a herdr or Orca pane that Persona does not drive
// through an app-server (it runs in its own process, or is not joined on one yet; codex_effort.go is the other route)
// gets its messages typed into its box, and now its settings too. Since 0.169, Codex's own /model takes the choice as
// arguments:
//
//	/model <model> --reasoning=<level>    /model --reasoning=<level>    /model <model>
//
// Codex applies it to this session only (its config.toml stays as it is), mid-turn too, from the next turn. The node
// types that line the way a person would, after the checks a message gets (a draft in the box or a dialog on the screen
// refuses, nothing typed), and counts the change as made only when the rollout records it: Codex writes
// thread_settings_applied with the thread's model and effort as soon as it applies them. The screen is read only for
// Codex's refusal, which is passed on in Codex's own words. With neither within codexSettingsWait, the change is
// reported as unconfirmed, and it is never typed again.

// codexModelArgsMinVersion is the first Codex whose /model takes the choice as arguments instead of opening its picker.
var codexModelArgsMinVersion = [3]int{0, 169, 0}

var (
	// codexSettingsWait bounds how long the rollout has to record a typed /model; codexSettingsLook is the pause between
	// two looks at the rollout and the screen. Tests shorten both.
	codexSettingsWait = 15 * time.Second
	codexSettingsLook = 250 * time.Millisecond
	// codexStartingRetry is the wait before the one retry a Codex that says it is still starting gets.
	codexStartingRetry = 2 * time.Second
)

// codexTerminal is a Codex on the terminal route whose /model takes arguments: the pane to type into, its rollout (where
// Codex records the change) and the Codex home the rollout is in (its models_cache.json says the efforts of each model).
type codexTerminal struct {
	pane, rollout, home string
}

type codexTerminalSettings struct {
	model, effort, tier string
}

// codexOnTerminal says whether session id is a live Codex on the terminal route: in a pane that takes keys (botmux's
// takes whole messages), not joined on an app-server (codex_effort.go drives that one), not a subagent (its parent drives
// it). Then t is where to type /model, or why is the coded refusal of a session whose change could not be made or
// confirmed that way: the running Codex is older than 0.169 (falling back to the rollout's cli_version when the running
// process cannot be read), or it has no rollout yet.
func (n *Node) codexOnTerminal(id string) (t codexTerminal, why error, ok bool) {
	return n.codexOnTerminalCtx(context.Background(), id, false)
}

func (n *Node) codexOnTerminalCtx(ctx context.Context, id string, fresh bool) (t codexTerminal, why error, ok bool) {
	n.mu.Lock()
	a, live := n.agents[id]
	n.mu.Unlock()
	if !live || a.Agent != "codex" || a.PaneID == "" || host.ParsePane(a.PaneID).Kind == host.Botmux {
		return codexTerminal{}, nil, false
	}
	_, thread, err := n.codexOwner(id)
	switch {
	case err == nil && (thread.joined || thread.parent != ""):
		return codexTerminal{}, nil, false // driven through its app-server, or a subagent
	case err != nil && !errors.Is(err, errCodexNoOwner):
		return codexTerminal{}, nil, false // which session this is, or what runs it, is in doubt
	}
	path := n.codexPath(id)
	if path == "" {
		return codexTerminal{}, refusal(proto.CodeModesCodexNoRollout, i18n.T(i18n.Default, "rpc-errors.modes_codex_no_rollout"), nil), true
	}
	if !versionAtLeast(n.codexTerminalVersion(ctx, a, path, fresh), codexModelArgsMinVersion) {
		return codexTerminal{}, refusal(proto.CodeModesCodexVersion, i18n.T(i18n.Default, "rpc-errors.modes_codex_version"), nil), true
	}
	return codexTerminal{pane: a.PaneID, rollout: path, home: codexHomeOf(path)}, nil, true
}

// codexTerminalRow projects the current settings and the choices supported by the terminal thread's model.
func (n *Node) codexTerminalRow(id string, s *proto.Session, m quickMeta) {
	t, why, ok := n.codexOnTerminal(id)
	if !ok || why != nil || s.Capabilities == nil {
		return
	}
	s.Capabilities.Model = proto.Bool(true)
	settings := n.codexTerminalSettingsOf(id, t, m)
	s.Model, s.Effort, s.ServiceTier = cmp.Or(settings.model, s.Model), settings.effort, settings.tier
	s.Efforts = codexEffortLevels
	if e, listed := codexModelEffortsIn(t.home, s.Model); listed {
		s.Efforts = e.levels
		if n.terminalSpeedAvailable(s) {
			s.ServiceTiers = codexSpeedChoices(e.tiers)
		}
	}
	if len(s.Efforts) == 0 {
		s.Effort = ""
	}
}

// codexTerminalSettingsOf uses native settings as soon as the rollout records a model. A rollout with only startup
// metadata has no turn settings yet, so read the launcher's options in the home identified by that rollout.
func (n *Node) codexTerminalSettingsOf(id string, t codexTerminal, m quickMeta) codexTerminalSettings {
	settings := codexTerminalSettings{model: m.model, effort: m.effort, tier: codexTierID(m.serviceTier)}
	if m.speed.Model != "" && !m.speed.At.Before(m.modelAt) {
		settings.model = m.speed.Model
	}
	if m.speed.Tier != "" && m.speed.At.After(m.serviceTierAt) {
		settings.tier = m.speed.Tier
	}
	if settings.model != "" {
		return settings
	}
	st, _ := n.state.get(id)
	settings.tier = cmp.Or(settings.tier, st.CodexStartTier)
	a, _ := n.agent(id)
	argv := a.ForegroundArgv
	var launcherModel string
	if len(argv) == 0 || progName(argv[0]) != "codex" {
		if launcher, ok := n.managedLauncher(st.Launcher); ok && launcher.AgentType() == "codex" {
			argv = append([]string{"codex"}, launcher.Args...)
			launcherModel = launcher.Model
		} else {
			argv, _ = n.codexArgv(st.Launcher)
			for len(argv) > 0 && shellcmd.AssignRe.MatchString(argv[0]) {
				argv = argv[1:]
			}
		}
	}
	settings.model = cmp.Or(st.Model, modelArg(argv), launcherModel)
	settings.effort = cmp.Or(settings.effort, st.ModelEffort)
	if t.home == "" {
		return settings
	}
	cfg, err := codexSourceConfig(argv, []string{"CODEX_HOME=" + t.home}, cmp.Or(st.Cwd, a.Cwd, m.start), n.home)
	if err != nil {
		return settings
	}
	model, _ := cfg["model"].(string)
	effort, _ := cfg["model_reasoning_effort"].(string)
	tier, _ := cfg["service_tier"].(string)
	settings.model = cmp.Or(settings.model, model)
	settings.effort = cmp.Or(settings.effort, effort)
	settings.tier = codexTierID(cmp.Or(settings.tier, tier, "default"))
	if settings.model == "" {
		for _, entry := range readCodexHomeModels(t.home) {
			if entry.Default {
				settings.model = entry.ID
				break
			}
		}
	}
	if settings.effort == "" {
		if entry, listed := codexModelEffortsIn(t.home, settings.model); listed {
			settings.effort = entry.def
		}
	}
	return settings
}

// setCodexTerminalSettings switches the Codex in t to model and / or effort ("" leaves one as it is) by typing Codex's
// own /model into its box.
func (n *Node) setCodexTerminalSettings(ctx context.Context, id string, t codexTerminal, model, effort string) (bool, error) {
	model, effort = strings.TrimSpace(model), strings.TrimSpace(effort)
	if model == "" && effort == "" {
		return false, nil
	}
	if model != "" && !proto.ValidModelID(model) {
		return false, fmt.Errorf("invalid model %q", model)
	}
	n.forgetMeta(n.transcriptPath(id)) // a change made at the computer a moment ago counts
	now := n.codexTerminalSettingsOf(id, t, n.metaOf(id))
	target, listed := codexModelEffortsIn(t.home, cmp.Or(model, now.model))
	switch {
	case effort != "":
		levels := codexEffortLevels // a model the cache does not name takes any of Codex's levels, as on the app-server
		if listed {
			levels = target.levels
		}
		if err := codexEffortRefusal(levels, effort); err != nil {
			return false, err
		}
	case listed && slices.Contains(target.levels, now.effort):
		// A model alone: Codex would put the new model on that model's default level. The app-server route keeps the
		// thread's effort when the new model takes it, and so does this one.
		effort = now.effort
	}
	if (model == "" || model == now.model) && (effort == "" || effort == now.effort) {
		return false, nil // what it runs with already
	}
	cmd, err := codexModelArgsCommand(model, effort)
	if err != nil {
		return false, err
	}
	return n.applyCodexTerminalSettings(ctx, id, t, cmd, codexTerminalSettings{model: model, effort: effort})
}

// applyCodexTerminalSettings retries only Codex's explicit temporary startup refusal.
func (n *Node) applyCodexTerminalSettings(ctx context.Context, id string, t codexTerminal, cmd string, target codexTerminalSettings) (bool, error) {
	for try := 0; ; try++ {
		err := n.typeCodexSettings(ctx, id, t, cmd, target)
		var starting codexStarting
		if !errors.As(err, &starting) {
			if err == nil {
				// The picker reads requested_model. Publish the pick only after Codex has
				// confirmed it, before the session notification can expose the old launch ID.
				if target.model != "" {
					n.noteModel(id, target.model, "")
				}
				n.forgetMeta(n.transcriptPath(id)) // the row shows what Codex just recorded, not a read from before it
				n.notifySessions()
				return true, nil
			}
			return false, err
		}
		if try > 0 {
			return false, refusal(proto.CodeModesCodexRefused, starting.Words, nil)
		}
		select { // nothing was applied: typed once more after a moment
		case <-ctx.Done():
			return false, refusal(proto.CodeModesCodexRefused, starting.Words, nil)
		case <-time.After(codexStartingRetry):
		}
	}
}

// typeCodexSettings types cmd into the Codex in t after the checks a message gets, then waits for the outcome: nil once
// the rollout records the requested settings, Codex's refusal once the screen shows one, else,
// after codexSettingsWait, the unconfirmed error. Model and effort changes take the input lock only while typing.
// Speed changes hold it in setSessionSpeed until confirmation.
func (n *Node) typeCodexSettings(ctx context.Context, id string, t codexTerminal, cmd string, target codexTerminalSettings) error {
	unlock := func() {}
	if target.tier == "" {
		unlock = n.execution().Writes().Take(id)
	}
	var once sync.Once
	release := func() { once.Do(unlock) }
	defer release()
	if err := n.codexReady(ctx, t.pane, target.tier != ""); err != nil {
		return err // a draft in the box, a dialog on the screen, the agent gone: nothing typed
	}
	before, _ := n.readPane(ctx, t.pane, "visible", 60)
	var from int64 // where the rollout ends now: only what Codex writes after it is this command's record
	if st, err := os.Stat(t.rollout); err == nil {
		from = st.Size()
	}
	if err := n.prompt(ctx, t.pane, cmd); err != nil {
		if r := deliveryRefusal(err); r != nil {
			return r
		}
		return uncertain(err)
	}
	if err := n.codexSubmitted(ctx, t.pane); err != nil {
		return err // the command may still be in the box: never typed again
	}
	n.execution().Input().Typed(t.pane, cmd)
	release() // typed: a message may follow now
	for deadline := time.Now().Add(codexSettingsWait); ; {
		if codexSettingsRecorded(t.rollout, from, target) {
			return nil
		}
		if after, err := n.readPane(ctx, t.pane, "visible", 60); err == nil {
			if err := codexTerminalOutcome(before, after, target); err != nil {
				if codexSettingsRecorded(t.rollout, from, target) {
					return nil // recorded meanwhile: the record, not a line on the screen, says the change took
				}
				return err
			}
		}
		if !time.Now().Before(deadline) {
			return codexSettingsUnconfirmed()
		}
		select {
		case <-ctx.Done():
			return codexSettingsUnconfirmed()
		case <-time.After(codexSettingsLook):
		}
	}
}

// forgetMeta has the next look at the transcript at path read what was written since the last read, even within
// metaMinInterval.
func (n *Node) forgetMeta(path string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if m, ok := n.metas[path]; ok {
		m.readAt = time.Time{}
		n.metas[path] = m
	}
}

// codexModelArgsCommand is the /model line that switches a Codex to model and / or effort ("" leaves either out): a
// model id held to the rule every model is (proto.ValidModelID: one word, no leading dash) and a level that is one
// lower-case word (whether the model takes it is checked before, codexEffortRefusal). Both empty is no command: a bare
// /model opens Codex's picker.
func codexModelArgsCommand(model, effort string) (string, error) {
	return codexmodel.ModelArgsCommand(model, effort)
}

// codexStarting is Codex's answer to a /model typed while its session is still starting: tried once more.
type codexStarting = codexmodel.StartingError

// codexTerminalOutcome is Codex's refusal of the /model typed between the screens before and after: a new line of
// after that starts with Codex's words that the model or level typed is unavailable, that the command takes no
// arguments now (Codex's Reserve) or an argument it does not know, that /model waits for the running task, or that the
// session is still starting (codexStarting). Its words are Codex's (Codex 0.169 to 0.171). nil when none shows: the
// rollout says whether the change took.
//
// A line is new when after has more copies of it than before: Codex prints the same refusal again for the same pick,
// below the first one still on the screen. The words count only at the start of a line, so a tool's output or the
// agent's text that quotes them is not taken for Codex's answer.
func codexTerminalOutcome(before, after string, target codexTerminalSettings) error {
	out := codexmodel.ClassifyOutcome(before, after, codexmodel.TerminalSettings{
		Model: target.model, Effort: target.effort, Tier: target.tier,
	})
	switch out.Kind {
	case codexmodel.OutcomeStarting:
		return codexStarting{Words: out.Words}
	case codexmodel.OutcomeRefused:
		return refusal(proto.CodeModesCodexRefused, out.Words, nil)
	}
	return nil
}

// codexSettingsRecorded says whether the rollout at path has, past offset from, Codex's record of the requested
// settings (empty fields are ignored): the thread_settings_applied it writes as soon as it applies a /model, and
// again when a turn starts. The bounded scan lives in termhost.CodexSettingsRecorded.
func codexSettingsRecorded(path string, from int64, target codexTerminalSettings) bool {
	return termhost.CodexSettingsRecorded(path, from, target.model, target.effort, target.tier)
}

// codexSettingsUnconfirmed is the answer when the command went in and the rollout did not show the change in time: it
// may yet take, so it is not called a failure, and nothing is typed again.
func codexSettingsUnconfirmed() error {
	data, _ := json.Marshal(map[string]any{"delivered": deliveredUnknown})
	return &rpc.Error{Code: proto.CodeModesCodexUnconfirmed, Message: i18n.T(i18n.Default, "rpc-errors.modes_codex_unconfirmed"), Data: data}
}

// codexHomeOf is the Codex home a rollout is in (<home>/sessions/YYYY/MM/DD/rollout-….jsonl), "" for one elsewhere.
func codexHomeOf(rollout string) string { return codexmodel.HomeOf(rollout) }

// codexPanePID caches the running Codex PID found for a terminal pane between session-list passes while the same
// process keeps running (procStartMark).
type codexPanePID struct {
	pid     int
	start   string
	checked time.Time
}

var (
	// codexBinaryVersionTimeout bounds one `<exe> --version` for a pane's running Codex.
	codexBinaryVersionTimeout = 2 * time.Second
	// codexBinaryVersionRetry: after `<exe> --version` fails or outputs no version, do not rerun on every list tick
	// until this passes (or the binary's mtime, size, or file identity changes).
	codexBinaryVersionRetry = time.Minute
	// codexPanePIDTTL bounds how long a live Codex pane's PID is reused between list passes while its start mark holds.
	codexPanePIDTTL   = 15 * time.Second
	codexPanePIDRetry = 5 * time.Second

	// Test hooks for resolving a pane process's executable and reading its `--version`.
	codexProcessExecPath = func(pid int) string { return processExecutable(pid) }
	codexProcessArgv     = func(pid int) ([]string, error) { return processArgv(pid) }
	codexRunVersion      = runCodexBinaryVersion
)

func runCodexBinaryVersion(ctx context.Context, exe string) ([]byte, error) {
	run, cancel := context.WithTimeout(ctx, codexBinaryVersionTimeout)
	defer cancel()
	cmd := exec.CommandContext(run, exe, "--version")
	cmd.WaitDelay = time.Second // a wrapper's child holding stdout open does not stall past the timeout
	return cmd.Output()
}

// codexTerminalVersion is the Codex version running in pane a (from its executable's `--version`, cached by path and
// mtime), falling back to the rollout's first session_meta cli_version when the pane process cannot be read (#13290).
func (n *Node) codexTerminalVersion(ctx context.Context, a host.Agent, rollout string, fresh bool) string {
	if exe := n.codexPaneExecutable(ctx, a, fresh); exe != "" {
		if v := codexBinaryVersion(ctx, exe); v != "" {
			return v
		}
	}
	return codexSessionVersion(rollout)
}

// codexPaneExecutable finds the executable path of the Codex running in pane a, "" when the process cannot be read
// (another user, a remote pane, or a host without process info).
func (n *Node) codexPaneExecutable(ctx context.Context, a host.Agent, fresh bool) string {
	if a.ForegroundPID > 0 {
		if _, exe := codexExecutableOfPIDs([]int{a.ForegroundPID}); exe != "" {
			return exe
		}
	}
	if !fresh {
		n.mu.Lock()
		cached, ok := n.codexPanePIDs[a.PaneID]
		n.mu.Unlock()
		if ok {
			if cached.pid > 0 && cached.start != "" && time.Since(cached.checked) < codexPanePIDTTL && procStartMark(cached.pid) == cached.start {
				if _, exe := codexExecutableOfPIDs([]int{cached.pid}); exe != "" {
					return exe
				}
			}
			if cached.pid == 0 && time.Since(cached.checked) < codexPanePIDRetry {
				return ""
			}
		}
	}
	var pid int
	var exe string
	if n.hosts != nil {
		lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		pids, err := n.paneProcesses(lookupCtx, a.PaneID)
		cancel()
		if err == nil {
			pid, exe = codexExecutableOfPIDs(pids)
		}
	}
	if exe == "" && n.codices != nil {
		n.codices.mu.Lock()
		rpid := n.codices.byPanePID[a.PaneID]
		n.codices.mu.Unlock()
		if rpid > 0 {
			pid, exe = codexExecutableOfPIDs([]int{rpid})
		}
	}
	if ctx.Err() == nil {
		var start string
		if pid > 0 {
			start = procStartMark(pid)
		}
		n.mu.Lock()
		if n.codexPanePIDs == nil {
			n.codexPanePIDs = map[string]codexPanePID{}
		}
		n.codexPanePIDs[a.PaneID] = codexPanePID{pid: pid, start: start, checked: time.Now()}
		n.mu.Unlock()
	}
	return exe
}

// codexExecutableOfPIDs picks the running Codex executable from a pane's foreground PIDs. The pure
// selection lives in codexdiscovery; the node test hooks feed the process readers at call time.
func codexExecutableOfPIDs(pids []int) (int, string) {
	return codexdiscovery.ExecutableOfPIDs(pids, codexProcessExecPath, codexProcessArgv)
}

func codexScriptInArgv(argv []string) string {
	return codexdiscovery.ScriptInArgv(argv)
}

// codexBinaryVersion returns the version reported by `<exe> --version`, cached by executable path and modification time
// (along with size and file identity so in-place writes, atomic replacements, and repointed symlinks all invalidate).
// The cache core lives in codexdiscovery; the node runner and retry window stay as the test seams below.
func codexBinaryVersion(ctx context.Context, exe string) string {
	return codexdiscovery.BinaryVersions.Version(ctx, exe, codexRunVersion, codexBinaryVersionRetry)
}

// codexSessionVersions caches the Codex version each rollout's session_meta names (codexRolloutVersion): it never
// changes, and serves as fallback when the pane process's executable cannot be read.
var codexSessionVersions = struct {
	sync.Mutex
	byPath map[string]string
}{byPath: map[string]string{}}

// codexSessionVersion is the Codex version that started the session whose rollout is path, "" when it names none.
func codexSessionVersion(path string) string {
	codexSessionVersions.Lock()
	v, ok := codexSessionVersions.byPath[path]
	codexSessionVersions.Unlock()
	if ok {
		return v
	}
	if v = codexRolloutVersion(path); v != "" { // none yet is not kept: a new rollout may not have its session_meta yet
		codexSessionVersions.Lock()
		if len(codexSessionVersions.byPath) >= 1024 {
			codexSessionVersions.byPath = map[string]string{}
		}
		codexSessionVersions.byPath[path] = v
		codexSessionVersions.Unlock()
	}
	return v
}

// codexHomeEfforts caches what each Codex home's models_cache.json says about its models' efforts, read again when the
// file changes: the session list asks on every refresh of a terminal-route Codex row.
var codexHomeEfforts = struct {
	sync.Mutex
	byHome map[string]codexHomeEffortsEntry
}{byHome: map[string]codexHomeEffortsEntry{}}

type codexHomeEffortsEntry struct {
	mod    time.Time
	size   int64
	models map[string]codexModelEfforts
}

// codexModelEffortsIn is what home's models_cache.json says about model's efforts (hidden models too); listed is false
// when it names no such model, or home has no cache to read.
func codexModelEffortsIn(home, model string) (e codexModelEfforts, listed bool) {
	if home == "" || model == "" {
		return codexModelEfforts{}, false
	}
	st, err := os.Stat(filepath.Join(home, "models_cache.json"))
	if err != nil {
		return codexModelEfforts{}, false
	}
	codexHomeEfforts.Lock()
	defer codexHomeEfforts.Unlock()
	cached, ok := codexHomeEfforts.byHome[home]
	if !ok || !cached.mod.Equal(st.ModTime()) || cached.size != st.Size() {
		models, _ := readCodexHomeModelEfforts(home)
		cached = codexHomeEffortsEntry{mod: st.ModTime(), size: st.Size(), models: models}
		codexHomeEfforts.byHome[home] = cached
	}
	e, listed = cached.models[model]
	return e, listed
}
