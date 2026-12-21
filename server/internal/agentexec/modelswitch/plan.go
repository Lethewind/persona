package modelswitch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// Planner constants mirrored from the node kernel vocabulary.
const (
	agyAgent  = "agy"
	codexEng  = "codex"
	claudeEng = "claude"
)

var plannerUUIDRe = lazyre.New(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// EnginePlan is what carrying out a cross-engine switch needs, worked out before
// the agent is quit. Root-only live handles (Agent/Host/PaneRef) stay as the
// host contract types.
type enginePlan struct {
	A         host.Agent
	H         host.Host
	Ref       host.PaneRef
	From      string
	To        string
	Own       string
	Cwd       string
	Legs      []proto.EngineLeg
	Parked    string
	ParkedLeg int
	ParkedCwd string
	Model     string
	Fresh     Execution
	Resume    Execution
}

// EnginePlan is the exported alias of enginePlan.
type EnginePlan = enginePlan

// SwitchPlan is the same shape for a same-engine launcher switch.
type switchPlan struct {
	A       host.Agent
	H       host.Host
	Ref     host.PaneRef
	Cwd     string
	Forward Execution
}

// SwitchPlan is the exported alias of switchPlan.
type SwitchPlan = switchPlan

// PlanEngineSwitch works out the cross-engine switch plan.
func PlanEngineSwitch(ctx context.Context, h PlanHost, id string, ps proto.PendingSwitch) (*EnginePlan, error) {
	to := ps.Agent
	if !IsSwitchEngine(to) {
		return nil, fmt.Errorf("unknown engine %q", to)
	}
	if ps.Model != "" && !proto.ValidModelID(ps.Model) {
		return nil, fmt.Errorf("invalid model %q", ps.Model)
	}
	if err := ValidEngineEffort(to, ps.Effort); err != nil {
		return nil, err
	}
	a, hh, ref, err := h.SwitchSession(ctx, id, true)
	if err != nil {
		return nil, err
	}
	p := &EnginePlan{A: a, H: hh, Ref: ref, From: AgentEngine(a), To: to, ParkedLeg: -1}
	if p.From == to {
		return nil, EngineUnsupported("it runs " + EngineName(to) + " already")
	}
	own, known := EngineOwnLauncher(h, id, p.From)
	if !known {
		return nil, EngineUnsupported("Persona cannot tell which launcher it runs on (it did not start it), so it could not bring it back on it")
	}
	if p.From == codexEng {
		if _, ok := h.CodexLauncher(ctx, own); !ok {
			return nil, EngineUnsupported(fmt.Sprintf("its launcher %s no longer runs Codex, so it could not be brought back on it", own))
		}
	}
	if p.From == agyAgent && !HasAgyCLILauncher(ctx, h, own) {
		return nil, EngineUnsupported(fmt.Sprintf("its launcher %s no longer runs Antigravity in a terminal, so it could not be brought back on it", own))
	}
	p.Own = own
	switch p.From {
	case claudeEng:
		p.Cwd = SwitchCwd(h, id, a)
	case codexEng:
		p.Cwd = h.CodexCwd(id)
	case agyAgent:
		p.Cwd = AgyCwd(h, id, a)
	}
	if !DirExists(p.Cwd) {
		return nil, EngineUnsupported("Persona cannot tell which folder its conversation belongs to")
	}
	if err := CheckEngineLauncher(ctx, h, ps.Launcher, to, ps.Model); err != nil {
		return nil, err
	}
	if st, ok := h.Session(id); ok {
		p.Legs = slices.Clone(st.EngineHistory)
	}
	p.Fresh = Execution{Model: ps.Model}
	switch to {
	case codexEng:
		if ps.Effort != EffortAuto {
			p.Fresh.Effort = ps.Effort
		}
	case agyAgent:
		effort := ps.Effort
		if effort == EffortAuto {
			effort = ""
		}
		model, err := h.AgyPaneStartModel(ctx, ps.Launcher, ps.Model, effort)
		if err != nil {
			return nil, Refusal(proto.CodeSwitchModelLocked, fmt.Sprintf("launcher %s would not run model %s: %v", ps.Launcher, ps.Model, err))
		}
		p.Fresh = Execution{Model: model, Effort: effort}
	}
	p.Resume = p.Fresh
	for k := len(p.Legs) - 1; k >= 0; k-- {
		if p.Legs[k].Agent != to {
			continue
		}
		parked := p.Legs[k].SessionID
		var why string
		if to == agyAgent && h.LauncherRemoteAgent(ps.Launcher) {
			why = "the launcher runs Antigravity on remote agents"
		} else {
			p.ParkedCwd, p.Resume.Model, why = ParkedEngine(ctx, h, p, parked, ps)
		}
		if why != "" {
			h.Logf("session %s: its earlier %s session %s is not resumed (%s): a fresh one takes the conversation", id, EngineName(to), parked, why)
		} else {
			p.Parked, p.ParkedLeg = parked, k
		}
		break
	}
	p.Model = firstNonEmpty(p.Fresh.Model, ps.Model, LauncherDefaultModel(h, ps.Launcher))
	return p, nil
}

// PlanSwitch works out a same-engine launcher switch plan.
func PlanSwitch(ctx context.Context, h PlanHost, id string, ps proto.PendingSwitch) (*SwitchPlan, error) {
	if ps.Model != "" && !proto.ValidModelID(ps.Model) {
		return nil, fmt.Errorf("invalid model %q", ps.Model)
	}
	if err := ValidModes("", ps.Effort); err != nil {
		return nil, err
	}
	a, hh, ref, err := h.SwitchSession(ctx, id, false)
	if err != nil {
		return nil, err
	}
	if _, known := h.OwnLauncher(id); !known {
		return nil, SwitchUnsupported("Persona cannot tell which launcher it runs on (it did not start it, and its environment names none), so it could not bring it back on it")
	}
	cwd := SwitchCwd(h, id, a)
	if cwd == "" {
		return nil, SwitchUnsupported("Persona cannot tell which folder its conversation belongs to")
	}
	dir, dirKnown, err := CheckSwitchLauncher(ctx, h, id, ps.Launcher, ps.Model)
	if err != nil {
		return nil, err
	}
	sourceState, _ := h.Session(id)
	forward := Execution{Source: sourceState.ModelSource, Model: ps.Model, PlanThen: h.PlanThenSafe(id)}
	if st, _ := h.Session(id); forward.Model == "" && st.Launcher == ps.Launcher && h.OffLauncherSafe(id) {
		forward.Model = st.Model
	}
	if forward.Model == "" {
		model, ok := h.SwitchModel(ps.Launcher, cwd, dir, dirKnown)
		if !ok {
			return nil, Refusal(proto.CodeSwitchPickModel, fmt.Sprintf("what launcher %s runs by default cannot be seen: pick one of its models", ps.Launcher))
		}
		forward.Model = model
	}
	return &SwitchPlan{A: a, H: hh, Ref: ref, Cwd: cwd, Forward: forward}, nil
}

// EngineOwnLauncher resolves the launcher an engine session runs on.
func EngineOwnLauncher(h PlanHost, id, engine string) (string, bool) {
	if engine == claudeEng {
		return h.OwnLauncher(id)
	}
	if st, ok := h.Session(id); ok && st.Launcher != "" {
		return st.Launcher, true
	}
	if engine == agyAgent {
		return agyAgent, false
	}
	return codexEng, false
}

// HasAgyCLILauncher reports whether launcher runs the Antigravity CLI on this machine.
func HasAgyCLILauncher(ctx context.Context, h PlanHost, launcher string) bool {
	if h.AgentKindOf(launcher, "") != agyAgent {
		return false
	}
	list, err := h.Launchers(ctx)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(list, func(l proto.Launcher) bool {
		return l.Name == launcher || (l.Name == agyAgent && l.Agent == agyAgent)
	})
}

// LauncherEngine resolves the agent family a launcher runs.
func LauncherEngine(ctx context.Context, h PlanHost, launcher string) (string, error) {
	if !shellcmd.NameRe.MatchString(launcher) {
		return "", fmt.Errorf("invalid launcher %q", launcher)
	}
	if err := h.EnsureManaged(ctx, launcher); err != nil {
		return "", err
	}
	if !h.KnownLauncher(ctx, launcher) {
		return "", Refusal(proto.CodeSwitchLauncherMissing, fmt.Sprintf("launcher %s is not on this computer", launcher))
	}
	if rid := h.RuntimeEngineID(launcher); rid != "" {
		if rid != agyAgent || !HasAgyCLILauncher(ctx, h, launcher) {
			return "", Refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s belongs to a runtime", launcher))
		}
	}
	return h.ResolveFamily(ctx, launcher)
}

// ResolveInteractivePlan classifies an interactive launcher via agentexec rules.
func ResolveInteractivePlan(ctx context.Context, h PlanHost, launcher string) (agentexec.LaunchPlan, error) {
	rules := agentexec.Rules{
		Probe: func(ctx context.Context, _ agentexec.LaunchPurpose, l proto.Launcher) (agentexec.AdapterKey, error) {
			return agentexec.AsAdapterKey(agentexec.Family(h.LauncherModelsAgent(ctx, l.Name, ""))), nil
		},
	}
	return rules.Resolve(ctx, agentexec.LaunchRequest{Purpose: agentexec.InteractiveSession, Launcher: proto.Launcher{Name: launcher}})
}

// AgyCwd resolves an Antigravity session's directory.
func AgyCwd(h PlanHost, id string, a host.Agent) string {
	if st, ok := h.Session(id); ok && st.Cwd != "" {
		return st.Cwd
	}
	return a.Cwd
}

// AgyParked decides whether a parked Antigravity leg can be resumed.
func AgyParked(h PlanHost, id, fallbackCwd string) (cwd, why string) {
	conv, ok := strings.CutPrefix(id, agyAgent+"-")
	if !ok || !plannerUUIDRe.MatchString(conv) {
		return "", "not an Antigravity conversation"
	}
	dir := h.AgyRootFor(conv)
	gone, held := h.AgyPresence(dir, conv)
	if gone {
		return "", "its Antigravity conversation is gone"
	}
	if held {
		return "", "an Antigravity process has it open"
	}
	cwd = fallbackCwd
	if st, ok := h.Session(id); ok && st.Cwd != "" && DirExists(st.Cwd) {
		cwd = st.Cwd
	}
	if !DirExists(cwd) {
		return "", "its folder cannot be told"
	}
	return cwd, ""
}

// CheckEngineLauncher verifies launcher can start engine with model.
func CheckEngineLauncher(ctx context.Context, h PlanHost, launcher, to, model string) error {
	agent, err := LauncherEngine(ctx, h, launcher)
	if err != nil {
		return err
	}
	if agent != to {
		return Refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s runs %s, not %s", launcher, agent, EngineName(to)))
	}
	switch to {
	case codexEng:
		if _, ok := h.CodexLauncher(ctx, launcher); !ok {
			if err := h.CodexFunctionLauncher(ctx, launcher, true); err != nil {
				return EngineUnsupported(err.Error())
			}
			return Refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s does not run Codex", launcher))
		}
	case agyAgent:
		if IsDesktopLauncher(launcher) {
			return Refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s does not run Antigravity in a terminal", launcher))
		}
		return nil
	default:
		if err := h.CodexFunctionLauncher(ctx, launcher, true); err != nil {
			return Refusal(proto.CodeSwitchOtherAgent, err.Error())
		}
	}
	if model != "" {
		if _, err := h.LauncherModelCheck(ctx, launcher, model); err != nil {
			return Refusal(proto.CodeSwitchModelLocked, fmt.Sprintf("launcher %s would not run model %s: %v", launcher, model, err))
		}
	}
	return nil
}

// LauncherDefaultModel returns the model a launcher names itself.
func LauncherDefaultModel(h PlanHost, launcher string) string {
	model := h.CachedLauncherModel(launcher)
	if !proto.ValidModelID(model) {
		return ""
	}
	return model
}

// ClaudeParked decides whether a parked Claude session can resume.
func ClaudeParked(ctx context.Context, h PlanHost, id string, ps proto.PendingSwitch) (cwd, model, why string) {
	switch {
	case !nodeclient.ValidSessionID(id):
		return "", "", "not a Claude Code session"
	case h.TranscriptPath(id) == "":
		return "", "", "its transcript is gone"
	}
	if _, live := h.Agent(id); live {
		return "", "", "it runs"
	}
	if r := h.OpenElsewhereRefusal(id); r != nil {
		return "", "", r.Error()
	}
	cwd = SwitchCwd(h, id, host.Agent{})
	if !DirExists(cwd) {
		return "", "", "its folder cannot be told"
	}
	dir, known := h.LauncherClaudeDir(ctx, ps.Launcher)
	if err := h.CheckSwitchConfigDir(id, ps.Launcher, dir, known); err != nil {
		return "", "", err.Error()
	}
	model = ps.Model
	if model == "" {
		m, ok := h.SwitchModel(ps.Launcher, cwd, dir, known)
		st, _ := h.Session(id)
		if !ok && st.Launcher != ps.Launcher {
			return "", "", "the model launcher " + ps.Launcher + " runs by default cannot be seen"
		}
		model = m
	}
	return cwd, model, ""
}

// CodexParked decides whether a parked Codex thread can resume.
func CodexParked(ctx context.Context, h PlanHost, id, launcher string) (cwd, why string) {
	if !h.CodexResumable(ctx, id) {
		return "", "something has it open, or it is not a terminal Codex thread"
	}
	if h.CodexResumeLauncher(ctx, launcher) != launcher {
		return "", "launcher " + launcher + " runs Codex in another home"
	}
	if h.CodexResumeRecent(id) {
		return "", "a resume of it may still be coming up"
	}
	cwd = h.CodexCwd(id)
	if !DirExists(cwd) {
		return "", "its folder cannot be told"
	}
	return cwd, ""
}

// EngineBusy classifies why an engine switch must wait.
func EngineBusy(ctx context.Context, h PlanHost, id, from string) string {
	if from == claudeEng {
		return h.SwitchBusy(ctx, id)
	}
	_ = h.RefreshHosts(ctx)
	b := h.BusyView(ctx, id, time.Now())
	if !b.Live {
		return ""
	}
	if from == agyAgent {
		if b.AgentStatus == proto.StatusBlocked || b.AgentStatus == proto.StatusWorking || b.WorkSent {
			return "the agent is " + firstNonEmpty(b.AgentStatus, proto.StatusWorking)
		}
		if b.Starting || b.InFlight {
			return "the agent is starting"
		}
		return ""
	}
	if b.AgentStatus == proto.StatusBlocked || b.AgentStatus == proto.StatusWorking && !b.CodexTurnOver {
		return "the agent is " + b.AgentStatus
	}
	if b.CodexTurnOK && b.CodexTurn != "" {
		return "the agent is working"
	}
	if b.Starting || b.InFlight {
		return "the agent is starting"
	}
	return ""
}

// ParkedEngine dispatches the parked-session decision for the plan's target engine.
func ParkedEngine(ctx context.Context, h PlanHost, plan *EnginePlan, id string, ps proto.PendingSwitch) (cwd, model, why string) {
	switch plan.To {
	case claudeEng:
		return ClaudeParked(ctx, h, id, ps)
	case codexEng:
		cwd, why = CodexParked(ctx, h, id, ps.Launcher)
	case agyAgent:
		cwd, why = AgyParked(h, id, plan.Cwd)
	}
	return cwd, plan.Fresh.Model, why
}

// ParkedNow reports why a parked session is no longer resumable.
func ParkedNow(ctx context.Context, h PlanHost, plan *EnginePlan, ps proto.PendingSwitch) string {
	_ = h.RefreshHosts(ctx)
	if _, live := h.Agent(plan.Parked); live {
		return "it runs again"
	}
	_, _, why := ParkedEngine(ctx, h, plan, plan.Parked, ps)
	return why
}

// SwitchCwd resolves the conversation directory for a switch.
func SwitchCwd(h PlanHost, id string, a host.Agent) string {
	st, _ := h.Session(id)
	path := h.TranscriptPath(id)
	if path == "" {
		return firstNonEmpty(st.Cwd, a.Cwd)
	}
	project := filepath.Base(filepath.Dir(path))
	cands := []string{st.Cwd, a.Cwd}
	if cwd := h.TranscriptCwd(path); cwd != "" {
		cands = append(cands, cwd)
	}
	for _, c := range cands {
		if c == "" {
			continue
		}
		if ClaudeProjectName(c) == project {
			return c
		}
		if real, err := filepath.EvalSymlinks(c); err == nil && ClaudeProjectName(real) == project {
			return c
		}
	}
	return ""
}

// CheckSwitchLauncher validates a same-engine launcher switch target.
func CheckSwitchLauncher(ctx context.Context, h PlanHost, id, launcher, model string) (string, bool, error) {
	if !shellcmd.NameRe.MatchString(launcher) {
		return "", false, fmt.Errorf("invalid launcher %q", launcher)
	}
	if err := h.EnsureManaged(ctx, launcher); err != nil {
		return "", false, err
	}
	if !h.KnownLauncher(ctx, launcher) {
		return "", false, Refusal(proto.CodeSwitchLauncherMissing, fmt.Sprintf("launcher %s is not on this computer", launcher))
	}
	if rid := h.RuntimeEngineID(launcher); rid != "" {
		return "", false, Refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s belongs to a runtime, not to Claude Code", launcher))
	}
	if IsDesktopLauncher(launcher) {
		return "", false, Refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s starts a new session in Claude's desktop app, not this one in its terminal", launcher))
	}
	if agent := h.LauncherModelsAgent(ctx, launcher, ""); agent != claudeEng {
		return "", false, Refusal(proto.CodeSwitchOtherAgent, fmt.Sprintf("launcher %s runs %s, not Claude Code", launcher, agent))
	}
	if model != "" {
		if _, err := h.LauncherModelCheck(ctx, launcher, model); err != nil {
			return "", false, Refusal(proto.CodeSwitchModelLocked, fmt.Sprintf("launcher %s would not run model %s: %v", launcher, model, err))
		}
	}
	dir, known := h.LauncherClaudeDir(ctx, launcher)
	return dir, known, h.CheckSwitchConfigDir(id, launcher, dir, known)
}

// IsDesktopLauncher reports a Claude desktop-app launcher name.
func IsDesktopLauncher(name string) bool {
	return name == "claude-desktop"
}

// ClaudeProjectName normalizes a directory to the project slug Claude uses.
func ClaudeProjectName(dir string) string {
	var b strings.Builder
	for _, c := range filepath.Clean(dir) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			b.WriteRune(c)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// DirExists reports whether path is an existing directory.
func DirExists(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// IsModelReplyError keeps errors.Is usable for the unconfirmed shape.
var _ = errors.Is
