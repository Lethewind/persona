package node

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/ultracode"
	codexcli "github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/mcpcatalog"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/secgate/secrets"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// start launches the selected agent in a new herdr tab and waits for its session: `<launcher> --session-id …` (or
// --resume) for Claude Code, waiting until claude is ready; a Codex launcher of the login shell with the first message
// (codex_start.go); pi, the Cursor CLI and the Antigravity CLI with `--model` and the first message delivered once they
// are up (workagent.go); a compatible CLI, or a launcher the user says runs another agent, without Claude's flags
// (start_agent.go).
// workspaceID puts the tab into an existing space (e.g. "new tab next to this agent"); otherwise the workspace named
// after the directory is reused or created.
// tabName names the herdr tab (hub picks one from the first message when the user gave none); empty: agent-<n>.
// newID is the id a new session gets (startAsync picked it already); empty: a fresh one.
// agentType is the agent the user picked for the launcher (claude, codex, traex, omp, pi, cursor, agy); empty: what
// the launcher runs.
// startOnce is the single start implementation. Callers go through n.start, which wraps it with the #19711
// herdr pane_not_found resync+recycle recovery and may invoke startOnce a second time on a recovered server.
func (n *Node) startOnce(ctx context.Context, cwd, launcher, prompt, resume, workspaceID, mode, effort, tabName, newID, agentType string, options ...modelExecution) (started *proto.Session, startErr error) {
	if id := cmp.Or(resume, newID); id != "" {
		// Until its process is listed, a read of it is an empty page (startingSession): a Resume keeps the record's
		// first start time, and its transcript may be gone (healClaudeRefusalTranscript) or never written (#11450).
		drop := n.startsBegun.begin(id, n.startWait())
		defer func() {
			if startErr != nil {
				drop()
			}
		}()
	}
	execution := executionOption(options)
	if record := execution.startEcho; record != nil {
		execution.startEcho = nil
		defer func() {
			if startErr == nil && started != nil {
				recordEchoStart(n, record, started.SessionID, prompt)
			}
		}()
	}
	if err := checkStartSpeedValue(execution.Speed, resume); err != nil {
		return nil, err
	}
	if proto.IsExternalLauncher(launcher) {
		return nil, nodeassistant.ExternalRefusal(ctx, "adapter_purpose_unsupported")
	}
	// A start named to a failed start's kept tab holds it from here, sync and async alike: newTab uses it, else it is
	// kept again when the start returns (startremedy.go).
	claim, claimErr := n.claimKeptTab(execution.InPane)
	if claimErr != nil {
		return nil, claimErr
	}
	defer claim.release()
	if claim != nil {
		ctx = context.WithValue(ctx, keptClaimKey{}, claim)
	}
	// The effort is checked against the agent this start actually dispatches: an explicit agentType wins over the
	// launcher's name, so a Claude start refuses ultra even on a launcher named codex.
	kind := n.startAgentType(launcher, agentType)
	if err := execution.check(kind); err != nil {
		return nil, err
	}
	// The owner is selected once from this early kind. The launcher list can refresh while
	// the start loads state and probes the launcher, so resolving it again later could turn a
	// Claude start into another family and leave a nil owner.
	owner := n.claudeOwner(kind)
	var argv []string
	codex := false
	explicitSpeed := proto.FasterSpeed(execution.Speed) || execution.ServiceTier != ""
	if explicitSpeed {
		argv, codex = n.codexLauncher(ctx, launcher)
		if execution.ServiceTier != "" {
			if !codex {
				return nil, unsupportedStartSpeed(launcher, execution.ServiceTier)
			}
		} else {
			if err := execution.applyStartSpeed(launcher, kind, codex); err != nil {
				return nil, err
			}
		}
		if execution.ServiceTier != "" {
			if err := n.checkCodexStartSpeed(ctx, launcher, execution.Model, execution.ServiceTier); err != nil {
				return nil, err
			}
		}
	}
	runs, refused := terminalLauncher(launcher, resume) // the desktop app's launcher runs in no terminal (claudedesktop_new.go)
	if refused != nil {
		return nil, refused
	}
	launcher = runs
	if execution.SecretTicket != "" && resume != "" { // a hand-off goes only to a new start (secgate/secrets)
		return nil, secrets.RefuseStart()
	}
	if resume != "" || newID != "" || execution.Visitor {
		if err := n.awaitStateLoaded(ctx); err != nil {
			return nil, err
		}
	}
	if execution.Visitor && resume != "" && !n.sessionFlags().Visitor(resume) {
		return nil, nodekit.ErrVisitorMismatch
	}
	visitor := (resume == "" && execution.Visitor) || n.sessionFlags().Visitor(resume) || n.sessionFlags().Visitor(newID)
	before := n.sessionsBefore(visitor)
	if visitor {
		if execution.SecretTicket != "" {
			return nil, nodekit.ErrVisitorSecret
		}
		execution.PlanThen = ""
		if kind == "codex" {
			mode, execution.Visitor = proto.ModePlan, true
			ctx = sessionassistant.WithNewID(ctx, newID)
		} else if owner.visitorDefaultMode() {
			mode = proto.ModeDefault
		}
	}
	if isGuest, isRoom, _, _, _ := n.guests(nil).Resolve(resume, cwd); isGuest {
		if isRoom {
			return nil, assistantguest.ErrRoomRecord
		}
		return nil, assistantguest.ErrAgent
	}
	if newID != "" {
		if isGuest, isRoom, _, _, _ := n.guests(nil).Resolve(newID, cwd); isGuest {
			if isRoom {
				return nil, assistantguest.ErrRoomRecord
			}
			return nil, assistantguest.ErrAgent
		}
	}
	if resume != "" && validID(resume) && n.codexPath(resume) != "" && !n.isAssistantSession(resume) {
		if _, live := n.agent(resume); !live { // a Codex thread nothing runs (codex_resume.go)
			s, err := n.resumeCodexSession(ctx, resume, launcher, prompt, mode)
			if err = n.noteUnisolatedVisitorStart(before, visitor, s, err, "codex"); err != nil {
				return nil, err
			}
			return s, nil
		} else if codexModeIsReadOnly(mode) {
			return nil, readonlyStartUnsupported() // CLI flags cannot constrain a process that is already running.
		}
	}
	if resume != "" && n.externalCodex(resume) {
		return nil, refusal("codex_read_only", "不能用启动器恢复外部 Codex 会话", nil)
	}
	cwd, launcher, err := n.checkStart(cwd, launcher, resume, mode, effort, kind)
	if err != nil {
		return nil, err
	}
	// Main-repo TRAE active launch is retired: active TRAE runs through the runtime/remote-driver extension, which
	// intercepts earlier in node.go. traex stays exempted from this generic unknown-family gate so the read-only/plan
	// block below keeps its structured readonly refusal; the writable retirement refusal follows that block.
	if owner == nil && kind != "codex" && kind != traexAgent && kind != ompAgent && workAgentKind(launcher, kind) == "" {
		return nil, unsupportedAgentTypeError(kind)
	}
	if runtime.GOOS == "windows" && owner != nil {
		cwd, err = owner.windowsStartDirectory(ctx, cwd)
		if err != nil {
			return nil, err
		}
	}
	var handoff secrets.Start
	if execution.SecretTicket != "" {
		handoff, err = secrets.Process().Reserve(execution.SecretTicket, kind, resume, n.secretLauncher(launcher))
		if err != nil {
			return nil, err
		}
		defer func() { // this start took the ticket: failed, nothing else may fetch its values (secgate/secrets)
			if startErr != nil {
				handoff.Drop()
				startErr = withoutAnswers(startErr) // nor can an answer start it again with them (start.continue)
			}
		}()
	}
	if kind == ompAgent {
		if launcher != ompAgent {
			// Only the launcher named omp is known to run omp: another one (a Codex launcher, a provider of no omp
			// command) would type something else into the pane and get the first message.
			return nil, fmt.Errorf("omp starts only with the launcher named omp, not %q", launcher)
		}
		if (resume != "" && execution.Model != "") || mode != "" || effort != "" || ultracode.Wanted(execution.Ultracode) {
			return nil, ompOptionsRefusal(ctx)
		}
		if execution.Model != "" {
			if err := n.checkOmpStartModel(ctx, launcher, execution.Model); err != nil {
				return nil, err
			}
		}
		if resume != "" {
			if a, ok := n.agent(resume); ok {
				return n.sessionFor(resume, a), nil // already running
			}
			// session.start holds n.execution().Recovery().Take(resume) (node.go), as a send to a stopped row does (ompcalls.go): a
			// second start or send waits for this resume and finds the session running above, so no second omp runs.
			// The guards a resume of any other agent passes (below): a session open elsewhere or owned by a runtime
			// is not started again. And not on Orca: an omp is resumed only in herdr (ompresume.go, #13597).
			if r := n.openElsewhereRefusal(resume); r != nil {
				return nil, r
			}
			// Only a runtime still connected owns it: one that listed it and left (its omp exited) does not keep the
			// session from its file.
			if h, _, _ := n.runtimes.belongs(resume); h != nil {
				return nil, refusal("runtime_session", i18n.T(i18n.From(ctx), "rpc-errors.runtime_session"), nil)
			}
			if n.startKind(ctx) == proto.EngineOrca {
				return nil, orcaResumeRefusal(ctx)
			}
			if _, err := n.resumeOmp(ctx, resume, ompResumeParams(ctx, resume, prompt)); err != nil { // ompresume.go
				return nil, err
			}
			if a, ok := n.agent(resume); ok {
				return n.sessionFor(resume, a), nil
			}
			return nil, refusal("not_running", "接着这个 omp 会话后没等到它的会话行，这次没有发送。", nil)
		}
	}
	if !explicitSpeed {
		argv, codex = n.codexLauncher(ctx, launcher)
	}
	if !codex && kind == "codex" && nativeHerdrCoreHost(n.startKind(ctx)) {
		argv, codex = []string{launcher}, true
	}
	if execution.ModelAliases != nil && (resume != "" || !owner.modelAliases() || codex) {
		return nil, refusal("model_aliases_unsupported", "model_aliases require a new Claude Code terminal session", nil)
	}
	execution.Orchestrator = execution.Orchestrator.Normalized()
	if !execution.Orchestrator.Empty() && (resume != "" || !workAgentFamily(workAgentKind(launcher, kind)).Orchestrator) {
		return nil, refusal("orchestrator_override_unsupported", "orchestrator settings require a new Antigravity session", nil)
	}
	var launch host.Launcher
	if codex && kind == "codex" && resume == "" && mode == "" && stockOrcaCodexArgv(launcher, argv) && n.startKind(ctx) == proto.EngineOrca {
		launch, err = n.launcherFor(n.startKind(ctx))
		if err != nil {
			return nil, err
		}
		argv, err = codexOrcaLaunchDefaults(ctx, launch, argv)
		if err != nil {
			return nil, err
		}
	}
	if backend := localws.LaunchFrom(ctx); backend != nil && codex && !execution.EnforceReadonly {
		argv = codexcli.WorktreeArgs(argv, mode, backend.Repositories(), codexstart.ValueFlags)
	}
	if codex && execution.SecretTicket != "" { // Codex would start without the values (secgate/secrets)
		return nil, secrets.RefuseStart()
	}
	if mode == "plan" || execution.EnforceReadonly || (codex && codexModeIsReadOnly(mode)) {
		if codex {
			if argv, err = n.codexReadonlyArgs(launcher, argv, mode); err != nil {
				return nil, err
			}
		} else if !owner.supportsReadonly() && !(mode == proto.ModePlan && resume == "" && !execution.EnforceReadonly &&
			n.workAgentPlanStartAllowed(ctx, workAgentKind(launcher, kind), launcher, argv)) {
			// This launcher path has no verified read-only argument mapping. New Cursor and Antigravity starts have
			// --mode plan (cursorModeFlags / agyModeFlags), unless OS-sandboxed EnforceReadonly is requested or the
			// Antigravity launcher carries conflicting permission flags.
			return nil, readonlyStartUnsupported()
		}
	}
	if ultracode.Wanted(execution.Ultracode) {
		if err := n.checkUltracodeStart(ctx, kind); err != nil {
			return nil, err
		}
	}
	if execution.Model != "" && kind != ompAgent && workAgentKind(launcher, kind) == "" {
		agent, err := n.launcherModelCheck(ctx, launcher, execution.Model)
		if err != nil {
			return nil, err
		}
		if agent != "claude" && agent != "codex" {
			return nil, errors.New("普通 Agent 的启动只支持 Claude Code 或 Codex 启动器")
		}
	}
	resumeWithTranscript := false
	if resume != "" {
		if a, ok := n.agent(resume); ok && !(a.Agent == "claude" && n.paneProcessStopped(ctx, resume, a.PaneID)) {
			if codexModeIsReadOnly(mode) && a.Agent == "codex" {
				return nil, readonlyStartUnsupported() // A live thread without a local rollout cannot acquire CLI flags either.
			}
			n.starts.recovered(resume)
			return n.sessionFor(resume, a), nil // already running
		}
		// A claude still alive on the session (Claude's desktop app, another terminal, suspended there) refuses: two
		// writers would corrupt its transcript. Otherwise the session resumes in the start's host, Orca like herdr: a
		// terminal opened in the session's worktree, a Claude session and, since #17044, a TRAE CLI one alike; a Codex
		// thread was resumed above (codex_resume.go), and a TRAE CLI that still runs in a pane is the running agent.
		if r := n.openElsewhereRefusal(resume); r != nil { // open in Claude's desktop app or a terminal (openelsewhere.go)
			return nil, r
		}
		if _, _, known := n.runtimes.belongs(resume); known { // an Orca native chat and the like: its runtime's, not a terminal's
			return nil, refusal("runtime_session", i18n.T(i18n.From(ctx), "rpc-errors.runtime_session"), nil)
		}
		// An id this computer has no transcript, record or start of is not one to resume, as `claude --resume` would
		// say: started under it, a new conversation would be listed under the id of another, which the manager tells
		// conversations by (a health chat's: #10941). A first start that failed keeps its start or its record (#861)
		// and starts under its id below.
		if !codex && owner != nil {
			if err := owner.checkResume(ctx, resume, execution); err != nil {
				return nil, err
			}
		}
		// Healing can remove the only turn. Use the same transcript decision for the launch flags and whether
		// to carry task instructions into the conversation (#12216).
		resumeWithTranscript = n.transcriptPath(resume) != ""
		if !resumeWithTranscript {
			execution.TaskInstructions = ""
		} else if st, ok := n.state.Get(resume); ok {
			execution.TaskInstructions = st.TaskInstructions()
		}
	}
	// Main-repo TRAE active launch is retired. A live TRAE pane attached above and a runtime/remote-driver-owned
	// session returned earlier; plan/read-only requests returned the structured readonly refusal. What remains is a new
	// TRAE start or a resume of a stopped local thread, which has no in-tree launcher and is refused with the generic
	// unsupported-family error. Read-only history and pane identity stay available independently of this gate.
	if kind == traexAgent {
		return nil, unsupportedAgentTypeError(traexAgent)
	}

	// New sessions start in the host the start named, else the default host.
	if launch == nil {
		launch, err = n.launcherFor(n.startKind(ctx))
		if err != nil {
			return nil, err
		}
	}
	var instructionFile, instructionChannel string
	if execution.TaskInstructions != "" {
		switch {
		case codex && len(codexTaskConfig(execution.TaskInstructions)) < termherdr.MaxResumeArgv-2048 &&
			n.taskCodexChannel(ctx, launcher, cwd, argv, codexPaneEnv(launch)):
			instructionChannel = "codex"
			argv = codexTaskArgs(argv, execution.TaskInstructions)
		case !codex && owner.taskInstructionsViaFile(ctx, launcher):
			instructionFile, err = owner.writeTaskInstructionFile(execution.TaskInstructions)
			if err != nil {
				return nil, err
			}
			instructionChannel = "claude"
		default:
			if clearingSession(ctx) == nil {
				previous, _ := n.state.Get(resume)
				prompt, err = nodekit.TaskResumeFallback(ctx, prompt, execution.TaskInstructions, resume != "", previous.TaskInstructionChannel())
				if err != nil {
					return nil, err
				}
			}
		}
	}
	prompt = nodekit.TaskFallback(prompt, execution.TaskAttachments)

	ws, err := n.tabSpace(ctx, launch, cwd, workspaceID)
	if err != nil {
		return nil, err
	}
	if codex { // codex_start.go
		if resume != "" { // a Codex thread is resumed above: this id is not one
			return nil, refusal(codexResumeRefused, "找不到这个 Codex 会话的记录，没法接着它：请在电脑上恢复（codex resume）。", nil)
		}
		s, err := n.startCodex(ctx, launch, cwd, launcher, argv, execution, prompt, ws, tabName, mode)
		if err == nil && strings.TrimSpace(prompt) != "" {
			n.codexGoalAfterStart(s.SessionID, s.PaneID, execution.Goal) // its first message is in (codex_start_goal.go)
		}
		if err = n.noteUnisolatedVisitorStart(before, visitor, s, err, "codex"); err != nil {
			return nil, err
		}
		return s, nil
	}
	if work := workAgentKind(launcher, kind); work != "" { // workagent.go
		if resume != "" {
			// Every engine alike: pi comes back through its runtime (pi.go), agy through its companion (agystopped.go).
			return nil, refusal("work_agent_resume", i18n.T(i18n.From(ctx), "rpc-errors.work_agent_resume"), nil)
		}
		if visitor && work == piAgent {
			if prompt != "" {
				return nil, nodekit.ErrVisitorMismatch
			}
			ctx = nodekit.WithVisitor(ctx)
		}
		s, err := n.startWorkAgentWithConfig(withAgyModelSource(ctx, execution.Source), launch, cwd, launcher, work, execution.Model, effort, mode, prompt, ws, tabName, "", execution.Orchestrator)
		if err = n.noteUnisolatedVisitorStart(before, visitor, s, err, work); err != nil {
			return nil, err
		}
		return s, nil
	}
	if owner == nil { // start_agent.go
		if mode != "" || effort != "" {
			return nil, fmt.Errorf("permission mode and effort are only supported for Claude starts")
		}
		s, err := n.startOtherAgent(ctx, launch, cwd, launcher, kind, prompt, resume, ws, tabName, execution)
		if err = n.noteUnisolatedVisitorStart(before, visitor, s, err, kind); err != nil {
			return nil, err
		}
		return s, nil
	}
	req := &claudeStartRequest{
		Ctx: ctx, Cwd: cwd, Launcher: launcher, Prompt: prompt,
		Resume: resume, Mode: mode, Effort: effort, TabName: tabName, NewID: newID,
		ResumeWithTranscript: resumeWithTranscript, Execution: execution, Launch: launch,
		Workspace: ws, InstructionFile: instructionFile, InstructionChannel: instructionChannel, Visitor: visitor, Handoff: handoff,
	}
	started, startErr = owner.Start(req)
	prompt = req.Prompt // the start-echo defer records the text actually sent
	return
}

// claudeStart owns a terminal Claude Code start; it may hold *Node for record/tab coordination.
type claudeStart struct{ n *Node }

// claudeOwner selects the Claude start owner from the family already resolved at the start
// entry. It must not re-resolve the launcher: the launcher list can refresh after that early
// kind is computed (state load, launcher probe), which could otherwise turn the family into
// another one and yield a nil owner mid-start. Other families get no owner and no shell type.
func (n *Node) claudeOwner(kind string) *claudeStart {
	if kind != "claude" {
		return nil
	}
	return &claudeStart{n: n}
}

// The selected Claude owner answers the shared admission; a nil owner (another family) answers false.
func (o *claudeStart) modelAliases() bool       { return o != nil }
func (o *claudeStart) visitorDefaultMode() bool { return o != nil }
func (o *claudeStart) asyncStart() bool         { return o != nil }
func (o *claudeStart) supportsReadonly() bool   { return o != nil }

// windowsStartDirectory moves a Windows Claude start into the assistant-owned directory when
// needed, creating it. It is called at the same admission point as before.
func (o *claudeStart) windowsStartDirectory(ctx context.Context, cwd string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	selected := claudeHomeStartDirectory(runtime.GOOS, "claude", cwd, home, assistantguest.AssistantDirOf(o.n.dir, o.n.home, ".persona/assistant"))
	if selected != cwd {
		if err := os.MkdirAll(selected, 0o700); err != nil {
			return "", err
		}
	}
	return selected, nil
}

// checkResume verifies the id is known and the pinned profile still matches before resuming.
func (o *claudeStart) checkResume(ctx context.Context, resume string, execution modelExecution) error {
	if !o.n.resumeKnown(ctx, resume) {
		return resumeUnknown()
	}
	if execution.ConfigDir == "" {
		o.n.healClaudeRefusalTranscript(resume)
	} else if profile := claude.TranscriptProfile(o.n.claudeTranscript(resume, true)); profile == "" || !nodeassistant.SameScopePath(profile, execution.ConfigDir) {
		return claudeTakeoverRefusal("changed")
	}
	return nil
}

// taskInstructionsViaFile reports whether this start carries task instructions through a file.
func (o *claudeStart) taskInstructionsViaFile(ctx context.Context, launcher string) bool {
	return o != nil && o.n.taskClaudeChannel(ctx, launcher)
}

// writeTaskInstructionFile writes the instructions to the file channel the owner selected.
func (o *claudeStart) writeTaskInstructionFile(text string) (string, error) {
	return o.n.taskInstructionFile(text)
}

// claudeStartRequest is the single parameter of the Claude start execution. Prompt is the
// initial first message; Start writes back the text actually sent after the ultracode hold-back
// into the same field, and startOnce's start-echo record (registered by the caller) reads it.
type claudeStartRequest struct {
	Ctx                  context.Context
	Cwd                  string
	Launcher             string
	Prompt               string
	Resume               string
	Mode                 string
	Effort               string
	TabName              string
	NewID                string
	ResumeWithTranscript bool
	Execution            modelExecution
	Launch               host.Launcher
	Workspace            string
	InstructionFile      string
	InstructionChannel   string
	Visitor              bool
	Handoff              secrets.Start // set when Execution has a secret ticket
}

func (o *claudeStart) Start(req *claudeStartRequest) (*proto.Session, error) {
	n := o.n
	ctx := req.Ctx
	cwd := req.Cwd
	launcher := req.Launcher
	prompt := req.Prompt
	resume := req.Resume
	mode := req.Mode
	effort := req.Effort
	tabName := req.TabName
	newID := req.NewID
	resumeWithTranscript := req.ResumeWithTranscript
	execution := req.Execution
	launch := req.Launch
	ws := req.Workspace
	instructionFile := req.InstructionFile
	instructionChannel := req.InstructionChannel
	visitor := req.Visitor
	if err := n.codexFunctionLauncher(ctx, launcher, true); err != nil {
		return nil, err
	}
	id := resume
	if id == "" {
		id = newID
	}
	if id == "" {
		id = newUUID()
	}
	// A resume can arrive without a launcher in its RPC params. Resolve the provider before writing settings, which
	// override parts of the environment personad launch will supply.
	managed, err := n.readyManagedLauncher(ctx, launcher)
	if err != nil {
		return nil, err
	}
	managedRestart, _ := ctx.Value(managedRestartKey{}).(bool)
	if managedRestart && (managed.Name == "" || managed.AgentType() != "claude") {
		return nil, refusal(notDelivered, "The managed Claude provider is no longer available to resume this conversation.", nil)
	}
	var profile []string
	if execution.ConfigDir != "" {
		if err := n.checkPinnedClaudeProfile(ctx, launcher, execution.ConfigDir); err != nil {
			return nil, err
		}
		profile = []string{execution.ConfigDir}
	}
	if err := n.claudeStartSignInRefusal(ctx, launcher, execution); err != nil {
		return nil, err
	}
	// Persona's hooks: a plugin, or in --settings for a claude that loads none (hooksplugin.go).
	settings, hooks := n.claudeStartSettings(ctx, launcher, "claude", cwd, profile...)
	if execution.RequireClaudeHooks && hooks == "" {
		return nil, claudeTakeoverRefusal("fork_only")
	}
	if execution.Source.Role == "" {
		execution.Source.Role = "task_agent"
	}
	execution.Source = sourceSession(execution.Source, id)
	if visitor {
		settings, err = n.isolatedSettingsFile(id, cwd, execution.ConfigDir, settings, hooks == "", true)
		if err != nil {
			return nil, err
		}
		settings, err = n.sourceClaudeSettingsFor(ctx, launcher, cwd, settings, execution.ConfigDir, execution.Source, true)
	} else {
		settings, err = n.sourceClaudeSettings(ctx, launcher, cwd, settings, execution.ConfigDir, execution.Source)
	}
	if err != nil {
		return nil, err
	}
	modelArg := n.claudeModelArg(launcher, execution.Model)
	managed, managedHere := n.managed.Launcher(launcher)
	// A local launcher's program maps model aliases itself.
	if resume == "" && !visitor && !managed.Local && (execution.ModelAliases != nil || managedHere && !anthropicEndpoint(managedBaseURL(managed))) {
		var aliases proto.ModelAliases
		if execution.ModelAliases != nil {
			aliases = *execution.ModelAliases
		}
		settings, modelArg, err = n.claudeModelAliasSettings(ctx, launcher, cwd, settings, aliases, claudeAliasRequest(execution, managed, managedHere))
		if err != nil {
			return nil, err
		}
	}
	// No tier alias on the command line for a gateway provider (#10365): its model for that tier, else its default.
	exposure := mcpcatalog.NewAgentExposure(n.dir, n.home, n.logf)
	previous, recorded := n.state.Get(id)
	mcpPolicy := exposure.WithClaudeProfile(exposure.ForStart(previous, recorded, resume != "", visitor, launcher, cwd), launcher, execution.ConfigDir,
		func() (string, bool) {
			dir, known := n.launcherClaudeDir(ctx, launcher)
			return n.claudeConfigPathForDir(dir), known && dir != ""
		})
	spec := claudeLaunch{Source: execution.Source, Launcher: launcher, ConfigDir: execution.ConfigDir, Settings: settings, Hooks: hooks, Model: modelArg, Effort: effort, Managed: managedRestart,
		Plugins: n.claudeLoadsPlugins(ctx) && !visitor, Visitor: visitor, TaskInstructionFile: instructionFile, Cwd: cwd, MCPPolicy: mcpPolicy}
	// A managed Space task runs in a sibling isolation directory: authorize its Space data root and exclude the
	// Space assistant instructions and control tree. Ordinary cwds return unchanged.
	if !visitor {
		var spaceSettingsErr error
		spec.Settings, spec.AdditionalDirs, spaceSettingsErr = n.localWorkspace().ApplySpaceClaudeLaunch(ctx, localWorkspaceHost{n: n}, spaceLaunchSettings(n), launcher, cwd, spec.Settings, spec.AdditionalDirs)
		if spaceSettingsErr != nil {
			return nil, spaceSettingsErr
		}
		if backend := localws.LaunchFrom(ctx); backend != nil && mode != "plan" {
			for _, repo := range backend.Repositories() {
				spec.AdditionalDirs = append(spec.AdditionalDirs, repo.CommonDir)
			}
		}
	}
	lineSpec := spec
	if execution.FastMode {
		lineSpec.Settings, err = n.claudeFastModeSettings(ctx, launcher, lineSpec.Settings, cwd)
		if err != nil {
			return nil, speedRefusal("agent_speed_unsupported", "Claude Code fast mode settings could not be prepared without replacing the launcher's settings; nothing started")
		}
	}
	// Refresh the shared MCP file before launching with its matching tool grants.
	if err := n.writeAgentMCPConfig(); err != nil {
		return nil, err
	}
	args := "--session-id " + id
	if resumeWithTranscript {
		args = "--resume " + id
	}
	prev, storedPick, hasPrev := n.state.ResumeRead(id)
	visitor = visitor || (hasPrev && prev.Visitor())
	enforceReadonly := execution.EnforceReadonly || (resume != "" && hasPrev && prev.DispatchReadonly())
	skipLive := secgate.SkipLiveRepliesForStart(execution.SkipLiveReplies, resume != "", hasPrev && prev.SkipLiveReplies())
	spec.Display, spec.SkipLiveReplies = secgate.LiveRepliesPluginDir(n.dir, liveRepliesDir, hooks, n.liveBook.Off(), skipLive, os.Stat), skipLive
	// Capture the pick before the tab opens: a new pick queued while the tab opens must not be failed by this resume.
	var resumePick *record.ResumePick
	if resume != "" {
		resumePick = n.resumeSelection(id, storedPick)
	}
	effectiveMode, storedMode, planThen, resumeMode, explicitMode, acceptBypass := secgate.ResolveClaudeStart(mode, execution.PlanThen, enforceReadonly, resume == "", func() string {
		return n.claudeGatewayDefaultMode(ctx, launcher, cwd, execution.ConfigDir, managed, managedHere)
	}, proto.PermissionModes)
	if visitor {
		effectiveMode, storedMode, planThen, resumeMode, explicitMode, acceptBypass = proto.ModeDefault, proto.ModeDefault, "", proto.ModeDefault, false, false
	}
	if enforceReadonly && lineSpec.Hooks == "" {
		if spec.Settings, err = n.claudeReadonlyStartSettings(spec.Settings); err != nil {
			return nil, err
		}
		if !execution.FastMode {
			lineSpec.Settings = spec.Settings
		} else if lineSpec.Settings, err = n.claudeReadonlyStartSettings(lineSpec.Settings); err != nil {
			return nil, err
		}
	}
	lineSpec.Mode, lineSpec.DispatchReadonly, lineSpec.Visitor, lineSpec.Display, lineSpec.SkipLiveReplies = effectiveMode, enforceReadonly, visitor, spec.Display, skipLive
	line := n.claudeCommandLine(lineSpec, args+modelpool.ModeFlags(effectiveMode, effort)+secgate.PlanThenFlags(effectiveMode, planThen, proto.PermissionModes), localShellQuote)
	if execution.SecretTicket != "" {
		line = req.Handoff.Command(line, n.launcherCommandQ(launcher, localShellQuote), n.bin, localShellQuote)
	}
	line = termherdr.WithVisitorEnv(termherdr.WithDispatchReadonlyEnv(line, enforceReadonly), visitor)
	ctx, err = n.prepareHerdrCoreProgram(ctx, launch, line, id)
	if err != nil {
		return nil, err
	}
	defer cleanupHerdrCoreStart(ctx)
	created, err := n.newTab(ctx, launch, cwd, ws, tabName, id) // retire.go
	if err != nil {
		return nil, err
	}
	pane := created.Pane.String()
	if name := n.starts.tabCreated(id, created.SlotID); name != "" { // named while the tab was being made
		_ = renameSlot(ctx, launch, created.SlotID, name)
	}

	n.notePaneStart(launcher) // not in the agent sandbox unless a managed launcher (agentsandbox.go)
	c := recordwire.ClaudeStart{Effort: effort, Mode: storedMode, PlanThen: planThen, InstructionFile: instructionFile, InstructionChannel: instructionChannel,
		ExplicitMode: explicitMode, Readonly: enforceReadonly, Visitor: visitor, SkipLiveReplies: skipLive, Policy: mcpPolicy}
	if n.state.StartClaude(id, n.resolveAlias, startPlaceOf(ctx, launch, pane, id), launcher, cwd, execution.terminal(), execution.Source, c, resumePick) {
		n.books().Picks().SettleResume(id, resumePick)
	}
	n.noteModes(id, storedMode, effort) // shown before the first prompt writes them down
	// The fresh shell at rest first: a question its startup files ask would eat the typed line's head (#2570).
	if err := n.settleShell(ctx, pane); err != nil {
		return nil, n.startTabFailed(ctx, launch, created, ws, id, err)
	}
	// herdr told it is Claude (hostherdr.go): a launcher that wraps another binary is otherwise not seen as one. The
	// node's directory in front, the assistant's environment left out (agentenv.go).
	shells := n.startPaneShells(ctx, launch, created)
	cmd := withHerdrAgent(typedHerdrAgent(launch, "claude", shells...), line)
	cmd = n.agentStartCommand(cmd, localShellQuote, shells...)
	if switchflow.CdFirst(ctx) { // a launcher switch in a shell that is not in the conversation's folder (sessionexec/switchflow/launcher.go)
		cmd = cdThen(cwd, cmd, shells...)
	}
	n.ultraSwitches().Begin(id, resume != "", n.startWait(), time.Now())
	typed, err := n.typeStart(ctx, launch, created, ws, id, cmd, shells...) // typedstart.go
	if err != nil {
		return nil, err
	}
	probe := n.probeFor(ctx, id, launcher, shells)
	probe.typed(typed)
	probe.acceptBypass = acceptBypass
	probe.declineExternalImports = claude.PluginWorktreeStartCwd(cwd, n.pluginWorktreesDir()) != ""
	a, err := n.waitReady(ctx, pane, probe)
	if rejected := (*startLineRejected)(nil); errors.As(err, &rejected) {
		// Nothing of it ran: typed once more as it was, once the shell is at rest again. A second refusal ends the start.
		n.logf("start %s: %v; typing it again", id, err)
		err = n.retypeStart(ctx, pane, typed)
		if err == nil {
			a, err = n.waitReady(ctx, pane, probe)
		}
	}
	typed.done()
	if err != nil {
		return nil, n.startTabFailed(ctx, launch, created, ws, id, err)
	}
	if b := localws.LaunchFrom(ctx); b != nil && n.backendAgentCwd(ctx, *a, true) != b.Root() {
		if resume == "" {
			closed := n.closeRejectedBackendTab(ctx, launch, created, ws)
			if err := b.RejectLaunch(id, closed); err != nil {
				return nil, err
			}
		}
		return nil, b.CwdMismatch()
	}
	n.bindPaneSeen(pane, id, time.Now)
	n.state.ConfirmPaneRun(id, pane, n.boot.node)
	n.starts.recovered(id)
	_ = launch.NameAgent(ctx, created.Pane, "j-"+id[:6])
	spec.Mode, spec.PlanThen, spec.DispatchReadonly, spec.Visitor = resumeMode, planThen, enforceReadonly, visitor // it resumes in the mode it started in (claudeResumeArgv, #18250)
	n.holdResume(ctx, launch, pane, id, spec)                                                                      // herdr's restore resumes it through the launcher (herdrresume.go)
	// The goal goes after the first prompt is in (startgoal.go): only a new Claude's here; a Codex's in startCodex's
	// caller above.
	goal := ""
	if resume == "" {
		goal = execution.Goal
	}
	// Before the first prompt; never a failed start: Claude is up, and ultracode_note says why it is not on.
	unsure, err := n.ultraSwitches().Start(ctx, id, pane, execution.Ultracode)
	if err != nil {
		n.logf("start %s: ultracode: %v", id, err)
	}
	if unsure && prompt != "" {
		// The command may still sit in the input box: the first prompt would be typed after it and sent with it. Left
		// to the user as one held back by a dialog is (firstPrompt).
		if err := n.checkPaneFor(ctx, pane, "claude", sendOpts{readBox: true}); err != nil {
			why := lostUltracode
			if rpcCode(err) == screen.DialogOpen {
				why = lostDialog
			}
			n.logf("start %s: first message held back after ultracode: %v", id, err)
			n.lostFirst.set(id, why, time.Now())
			prompt = ""
		}
	}
	if prompt == "" && goal != "" {
		n.logf("start %s: no first message went in, so no goal is set", id)
	}
	if prompt != "" {
		// Checked against the transcript and typed again when it was dropped; one that never goes in leaves the
		// session needing the user, with why, not idle (firstprompt.go).
		if err := n.firstPrompt(ctx, pane, id, prompt, a, goal); err != nil {
			if adoptedPane(ctx) != nil && !errors.Is(err, host.ErrNotDelivered) && !errors.Is(err, host.ErrNoAgent) {
				return nil, modelswitch.UnconfirmedStart(err) // a switch's message (sessionexec/switchflow/move.go) may be in the claude
			}
			return nil, err
		}
	}
	req.Prompt = prompt // handed back to startOnce's start-echo record
	return n.sessionFor(id, *a), nil
}

// resumeUnknown refuses a resume of an id the computer never had (resumeKnown), or one an extension may not resume
// here (resumeOutsideHealth): the same words for both, so the refusal does not say which. The hub words it in the
// request's language by its code (apierr).
func resumeUnknown() error {
	return refusal(proto.CodeResumeUnknown, i18n.T(i18n.Default, "rpc-errors.resume_unknown"), nil)
}

// resumeKnown: this computer has something of conversation id to resume: its transcript, a start of it (one that
// failed included), a Claude process of it that it saw (a hook's SessionStart before a first message wrote the
// transcript, agentexec/claude/ultracode), or its record (once the hub's copy of the records has come, or the start's time is up).
func (n *Node) resumeKnown(ctx context.Context, id string) bool {
	if n.transcriptPath(id) != "" || n.starts.get(id) != nil {
		return true
	}
	if n.ultracodeBook.Known(id) {
		return true
	}
	_ = n.state.Loaded(ctx)
	_, ok := n.state.Get(id)
	return ok
}

// resumeOutsideHealth: this computer knows where conversation id started, and every directory it knows it by is
// outside every space (identity.InSpace) and the Agent folders kept out of Persona. The hub asks it (session.start's
// resume_outside_health) for a resume an extension's token names that its computer does not list (#10941): a quiet chat
// leaves the list after a week, or sooner on a busy computer, and a stopped Agent takes no message, so a resume is the
// only way back to one the extension started.
//
// Where it started is read only from what no resume rewrites: its transcript's or rollout's head (where it started and
// last was, the assistant's own health project too), its omp session file (where `omp --resume` opens it, one Persona
// did not start too), or the record of an engine runtime's start (EngineRuntime: the node has no transcript under the
// id Persona named such an Agent by). Its terminal record, a start of it and its running agent only add directories to
// refuse on: a resume writes a terminal record anew with the folder the resume names, and the apps name a run's latest
// folder, so once a health run's transcript is gone its record alone could say outside (#12097). One it has nothing of,
// nothing else of, or a transcript whose head names no directory, is refused like one of the space: either would let
// the extension start a conversation the manager takes for another, or run one of the space outside it.
func (n *Node) resumeOutsideHealth(ctx context.Context, id string) bool {
	id = n.resolveAlias(id)
	var dirs []string
	started := false
	if p := n.transcriptPath(id); p != "" {
		st, err := os.Stat(p)
		if err != nil {
			return false
		}
		m := n.meta(p, st)
		if m.start == "" {
			return false
		}
		dirs = append(dirs, m.start, m.cwd, n.assistantDirOfProject(filepath.Base(filepath.Dir(p))))
		started = true
	}
	if r := n.starts.get(id); r != nil {
		dirs = append(dirs, r.session.Cwd)
	}
	if a, ok := n.agent(id); ok {
		dirs = append(dirs, a.Cwd, a.ForegroundCwd)
	}
	if s, ok := n.ompResumeSession(id); ok && s.Cwd != "" {
		dirs = append(dirs, s.Cwd)
		started = true
	}
	if n.state != nil {
		if n.state.Loaded(ctx) != nil {
			return false // its record, which may say the space, is not in yet
		}
		if st, ok := n.state.Get(id); ok {
			dirs = append(dirs, st.Cwd())
			started = started || st.EngineRuntime() != "" && st.Cwd() != ""
		}
	}
	for _, d := range dirs {
		if d != "" && (identity.InSpace(d) || n.claudeDirsOwner().CwdBlocked(d)) {
			return false
		}
	}
	return started
}

// retypeStart types a start's line again into pane once its shell is at rest (settleShell), after leaving the
// continuation prompt a cut quote left it at (Ctrl-C).
func (n *Node) retypeStart(ctx context.Context, pane string, typed *typedStart) error {
	if err := n.settleShell(ctx, pane); err != nil {
		return err
	}
	if shown, err := n.readPane(ctx, pane, "visible", 60); err == nil && nodekit.ShellContinuation(lastLine(shown)) {
		_ = n.sendKeys(ctx, pane, "ctrl+c")
		if err := n.settleShell(ctx, pane); err != nil {
			return err
		}
	}
	return typed.again(ctx)
}

// startTabFailed is the error of a start that failed in the tab it made, created, and closes the tab: an agent that
// came up after the start gave up would sit there unbound, and a retry opens another. Two failures keep it for
// keptStartWait instead, with where it is (withKeptTab): a shell waiting on its startup question (shell_waiting),
// which someone may answer, and a claude whose own screen stopped before its input box (agent_start_stalled), which
// someone may look at. A line the shell did not take twice is start_line_rejected. The tab's last lines go with the
// error: in its data (screen) for a coded one, else after its text.
func (n *Node) startTabFailed(ctx context.Context, launch host.Launcher, created *host.Created, ws, id string, err error) error {
	pane := created.Pane.String()
	shown, _ := n.readPane(ctx, pane, "recent-unwrapped", 2*screen.DialogLines)
	tail := lastLines(shown, 12)
	keep := func(e error) error {
		if adoptedPane(ctx) != nil { // the user's own pane ("Run Agent Here"): theirs to keep, never closed later
			return e
		}
		return withKeptTab(e, pane, n.keepStartTab(launch, created, ws, id))
	}
	var stalled *claude.Stalled
	var rejected *startLineRejected
	switch {
	case rpcCode(err) == proto.CodeShellWaiting:
		return keep(err)
	case errors.As(err, &stalled):
		// The whole screen, as a dialog is read (screen.DialogLines): whoever remedies the start reads what stopped it
		// (an unrecognized dialog's question and every choice), not only its last rows.
		whole := screen.StalledScreen(shown)
		return keep(refusal(proto.CodeAgentStartStalled, fmt.Sprintf("%v\n%s", err, whole), map[string]any{"screen": whole}))
	case errors.As(err, &rejected):
		n.closeFailedStartTab(ctx, launch, created, ws, id)
		return refusal(proto.CodeStartLineRejected, fmt.Sprintf("%v, twice; the tab is closed\n%s", err, tail),
			map[string]any{"line": rejected.line, "screen": tail})
	}
	n.closeFailedStartTab(ctx, launch, created, ws, id)
	if rpcCode(err) != "" { // the tab's shell said why (shellmiss.go): its tail would only repeat the command
		return err
	}
	return fmt.Errorf("%w\n%s", err, tail)
}

// closeFailedStartTab closes the fresh tab created for a failed start. When a
// fresh backend workspace launch is active and the tab is positively confirmed
// closed (never for an adopted pane or a pinned resume), it releases the
// workspace launch receipt so the next retry does not deadlock on
// task_workspace_operation_unknown.
func (n *Node) closeFailedStartTab(ctx context.Context, launch host.Launcher, created *host.Created, ws, id string) bool {
	if b := localws.LaunchFrom(ctx); b != nil && b.Fresh() {
		if adoptedPane(ctx) != nil {
			return false
		}
		closed := n.closeRejectedBackendTab(ctx, launch, created, ws)
		if closed {
			if err := b.ClearConfirmedClosedLaunch(id); err != nil {
				n.logf("backend workspace launch clear failed: %v", err)
			}
		}
		return closed
	}
	return n.closeNewTab(ctx, launch, created, ws)
}

// checkStart validates a start's arguments and returns the directory (~ expanded, home when empty) and launcher.
// agentType is the agent the start dispatches (start's kind: an explicit agent_type wins); empty: the launcher's own.
func (n *Node) checkStart(cwd, launcher, resume, mode, effort, agentType string) (string, string, error) {
	if proto.IsExternalLauncher(launcher) {
		return "", "", nodeassistant.ExternalRefusal(context.Background(), "adapter_purpose_unsupported")
	}
	if launcher == "" {
		launcher = "claude"
	}
	if !validNodeLauncherName(launcher) && n.runtimeOf(launcher) == nil {
		return "", "", fmt.Errorf("invalid launcher %q", launcher)
	}
	if resume != "" && !validID(resume) {
		return "", "", fmt.Errorf("invalid session id %q", resume)
	}
	kind := agentType
	if kind == "" {
		kind = launcherAgentType(launcher)
		if strings.HasPrefix(launcher, agyProfilePrefix) {
			kind = agyAgent
		}
	}
	if err := validModesFor(kind, mode, effort); err != nil {
		return "", "", err
	}
	cwd = proto.ExpandHome(cwd, n.home)
	if cwd == "" {
		cwd = n.home
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return "", "", startDirectoryRefusal(cwd, err)
	}
	return cwd, launcher, nil
}

// A nil stat error here means the path exists but is not a directory.
func startDirectoryRefusal(cwd string, err error) error {
	data := map[string]any{"directory": cwd, "retryable": false}
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, localws.ErrWorkspaceNotDirectory) {
		return refusal(proto.CodeDirectoryUnavailable, "cannot access start directory", data)
	}
	return refusal(proto.CodeDirectoryMissing, fmt.Sprintf("directory %s does not exist", cwd), data)
}

// tabLabels are the names of the workspace's tabs.
func (n *Node) tabLabels(ctx context.Context, launch host.Launcher, ws string) map[string]bool {
	taken := map[string]bool{}
	h, ok := launch.(host.Host)
	if !ok {
		return taken
	}
	if snap, err := h.Snapshot(ctx); err == nil {
		for _, t := range snap.Slots {
			if t.SpaceID == ws {
				taken[t.Label] = true
			}
		}
	}
	return taken
}

func tabLabel(name string, taken map[string]bool) string { return nodekit.TabLabel(name, taken) }

// workspaceFor reuses the workspace named after the project directory (the user keeps one workspace per project).
func (n *Node) workspaceFor(ctx context.Context, launch host.Launcher, cwd string) (string, error) {
	if _, ok := launch.(*herdrCoreHost); ok {
		// The app's folder identity is resolved on each layout retry. Passing an id here would turn an automatic
		// choice into an explicit destination and miss a space created concurrently for the same directory.
		return "", nil
	}
	var startErr error
	if _, ok := launch.(*herdrHost); ok {
		startErr = n.ensureHerdr(ctx, "start or resume a session") // herdrstart.go
	}
	wss, err := launch.Spaces(ctx)
	if _, orca := launch.(*orcaHost); orca && err != nil && orcaUnreachable(err) {
		return "", orcaMissing(err) // Orca's words, not herdr's (orcaengine.go)
	}
	if err != nil {
		// Nothing was started or typed: say so, and what to do, instead of herdr's own words (the app showed
		// "herdr workspace list: exec: \"herdr\": executable file not found").
		// The hub words it in the reader's language by its engine and reason (apierr's engineMissingKeys, #17057).
		name, kind := n.defaultEngineName(), n.defaultKind()
		if k := n.startKind(ctx); proto.EngineNames[k] != "" && k != n.defaultKind() {
			name, kind = proto.EngineNames[k], k // a start that named its host
		}
		reason := engineUnavailable
		if startErr != nil && !errors.Is(startErr, errHerdrNotInstalled) {
			reason = engineStartFailed
		}
		detail := name + ": " + err.Error()
		if _, ok := launch.(*herdrHost); ok {
			detail = herdrMissingDetail(err, startErr)
		}
		data := map[string]any{"detail": detail, "engine": kind, "reason": reason}
		key, args := "rpc-errors.engine_"+reason, i18n.Args{"engine": name}
		// The other engines this computer has, and where to switch to one (#31300): a computer never set keeps herdr.
		if others := n.otherAvailableEngines(kind); len(others) > 0 {
			data["available"] = others
			key, args["available"] = key+"_switch", engineNamesText(i18n.From(ctx), others)
		}
		return "", refusal(engineMissing, i18n.T(i18n.From(ctx), key, args), data)
	}
	base := filepath.Base(cwd)
	for _, w := range wss {
		if orcahost.StandsForFolder(w, base) {
			return w.ID, nil
		}
	}
	return "", nil
}

// otherAvailableEngines are the engines this computer was found to have, as last told to the hub (node.info, then
// engines.changed), other than missing: what an engine_missing refusal offers to switch to. Nothing is probed here.
func (n *Node) otherAvailableEngines(missing string) []string {
	var others []string
	for _, id := range proto.AvailableEngineHosts(n.engRep.Found()) {
		if id != missing {
			others = append(others, id)
		}
	}
	return others
}

// engineNamesText is the engines' names as the app shows them, listed in l.
func engineNamesText(l i18n.Lang, ids []string) string {
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		names = append(names, cmp.Or(proto.EngineNames[id], id))
	}
	return strings.Join(names, i18n.T(l, "rpc-errors.engine_list_separator"))
}

func (n *Node) sessionFor(id string, a host.Agent) *proto.Session {
	title := a.Title
	if isStartScriptTitle(title) {
		title = ""
	}
	s := &proto.Session{
		SessionID: id, Cwd: n.reportedAgentCwd(context.Background(), id, a), Status: a.AgentStatus, PaneID: a.PaneID, TabID: a.TabID,
		WorkspaceID: a.WorkspaceID, AgentName: a.Name, Title: title, Agent: a.Agent, UpdatedAt: time.Now().UTC(), // just started
	}
	_ = n.refreshHosts(context.Background())
	if a.Agent == agyAgent {
		n.agyPaneTitleIn(s, n.agyConversation(id, a.PaneID), nil)
	}
	n.placeIn(s, a)
	n.decorateIn(s, nil)
	s.PermissionMode, s.Effort = n.modesOf(id)
	if why := n.lostFirstPrompt(id, s.Status); why != "" { // firstprompt.go
		s.Status, s.AttentionReason = proto.StatusBlocked, why
	}
	return s
}

// close quits any Claude running in the machine's engine (started by Persona or by hand) and closes its pane: herdr
// closes its tab, or in a split tab only its own pane, so the other panes survive; herdr-core ends its terminal.
// Its user-action callers hold the recovery and typing locks, including retire's already-checked turn.
func (n *Node) close(ctx context.Context, id string) error {
	return n.closeWithCause(ctx, id, proto.StopUser)
}

// closeWithCause is close recording cause: the user's (saved and read back before anything is closed), or an
// automatic one (idle, task_completed: #10355), which is recorded only once the close went through, as an automatic
// stop's is (retire.go).
func (n *Node) closeWithCause(ctx context.Context, id string, cause proto.StopCause) (err error) {
	return n.closeWithCauseChecked(ctx, id, cause, nil)
}

func (n *Node) closeWithCauseChecked(ctx context.Context, id string, cause proto.StopCause, before func() error) (err error) {
	if err := n.switching().Refusal(id); err != nil { // a launcher switch, maybe on the last connection's Node
		return err
	}
	a, live := n.agent(id)
	st, mine := n.state.Get(id)
	if host.ParsePane(st.Pane()).Kind == host.Orca {
		if h := n.hosts.Get(host.Orca); h != nil {
			// An Agent that just quit can still be in the poll cache. Do not
			// send interrupts to its shell or close it as a live Agent.
			if err := n.refreshHosts(ctx, h); err != nil {
				return err
			}
			a, live = n.agent(id)
			st, mine = n.state.Get(id)
		}
	}
	if route, routed := sessionRouteFrom(ctx); routed && route.Kind == proto.SessionRouteTerminal &&
		(!live || a.PaneID == "" || a.AgentStatus == proto.StatusOffline || terminalRouteID(a.PaneID) != route.ID) {
		return routeUnavailable(route)
	}
	paneGone := false
	if cause == proto.StopUser {
		if err := n.saveStopCause(ctx, id, proto.StopUser); err != nil {
			return err
		}
		defer n.state.Stopped(id, proto.StopUser)
	} else {
		n.state.Stopped(id, proto.StopUnknown) // an automatic close that fails grants no recovery
		defer func() {
			if err == nil && !paneGone {
				n.state.Stopped(id, cause)
			}
		}()
	}
	if !live {
		if before == nil {
			if handled, err := n.closeOutsideClaudeCLI(ctx, id); handled {
				return err
			}
		}
		if mine {
			_, err := n.closeAfterExit(ctx, id, st, before)
			if err == nil {
				n.readonlyReports.Make().RevokeSession(id)
			}
			return err
		}
		return failure("close_not_in_terminal", i18n.T(i18n.From(ctx), "rpc-errors.close_not_in_terminal"), nil)
	}
	h, ref, err := n.paneHost(a.PaneID) // a host that cannot close it is not interrupted first
	if err != nil {
		return err
	}
	org, ok := h.(host.Organizer)
	if !ok {
		return unsupported(h)
	}
	confirmGone := func() error {
		paneGone = true
		if err := n.confirmHerdrPaneGone(ctx, id, a.PaneID); err != nil {
			return err
		}
		n.readonlyReports.Make().RevokeSession(id)
		return nil
	}
	if before != nil {
		if err := before(); err != nil {
			return err
		}
	}
	if ref.Kind == host.Herdr {
		if err := nodekit.SaveTerminalTail(ctx, n.hosts.Get(host.Herdr), ref, id, n.dir, writeFileAtomic); err != nil {
			if herdr.IsPaneNotFound(err) {
				return confirmGone()
			}
			return err
		}
	}
	_, err = termhost.NewPaneCloseDriver(h, org, ref, a.WorkspaceID, a.TabID, before).
		Close(ctx, agentexec.SessionBinding(id), agentexec.CloseRequest{})
	if herdr.IsPaneNotFound(err) {
		return confirmGone()
	}
	if err == nil {
		n.readonlyReports.Make().RevokeSession(id)
	}
	return err
}

// exitAgent is a message that only says to quit: a running agent is stopped as session.stop does (its tab stays with
// the shell, retire.go), and one already stopped is left as it is rather than resumed in a new tab just to quit there.
// It runs inside send's turn for the session, so it does not take the typing lock again as stop does.
func (n *Node) exitAgent(ctx context.Context, id string) error {
	// Recorded as an exit, not the user's Stop: the session ended (the owner's close-on-end setting, #10355, closes
	// its terminal; a Stop keeps it). Neither permits a supervisor resume.
	if err := n.saveStopCause(ctx, id, proto.StopExit); err != nil {
		return err
	}
	defer n.state.Stopped(id, proto.StopExit)
	a, ok := n.agent(id)
	if !ok {
		n.readonlyReports.Make().RevokeSession(id)
		return nil
	}
	_, err := n.quitAgent(ctx, id, a.PaneID)
	if err == nil {
		n.readonlyReports.Make().RevokeSession(id)
	}
	return err
}
