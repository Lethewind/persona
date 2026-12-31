package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/agentnaming"
	"github.com/nwverse/persona/server/internal/assistant/custody/custodyadapt"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/dispatchlimit"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	placementrank "github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Cross-machine dispatch (dispatch_start / dispatch_read); off unless agents.dispatch.enabled is true.
var dispatchToolNames = []string{"dispatch_start", "dispatch_read"}

func isDispatchTool(name string) bool { return slices.Contains(dispatchToolNames, name) }

// dispatchTools are the dispatch tools when the switch is on, none otherwise.
func (s *Service) dispatchTools(ctx context.Context) []proto.Tool {
	if !s.hello(ctx).Agents.Dispatch.On() {
		return nil
	}
	return toolsNamed(dispatchToolNames)
}

const (
	// dispatchSettingKey holds the dispatched tasks ([]dispatchTask): who may read which session survives a restart.
	dispatchSettingKey = "agents.dispatch.tasks"
	dispatchKeep       = 7 * 24 * time.Hour
	dispatchKeepMost   = 200
	// dispatchStartGrace: a task this young counts as working although its session does not say so yet.
	dispatchStartGrace = 2 * time.Minute
	// dispatchWaitMost bounds one dispatch_read wait: a tool call held longer risks its caller's own timeout.
	dispatchWaitMost = 50 * time.Second
)

// dispatchPoll is how often a waiting dispatch_read looks at the task's session.
var dispatchPoll = 2 * time.Second

// dispatchTask is one subtask an agent handed to another computer.
type dispatchTask struct {
	FromMachine string    `json:"from_machine"`
	FromSession string    `json:"from_session"`
	Machine     string    `json:"machine"`
	Session     string    `json:"session"`
	Cwd         string    `json:"cwd,omitempty"`
	Title       string    `json:"title,omitempty"`
	At          time.Time `json:"at"`
	a2a         *a2aTask
}

// dispatchBook is the dispatched tasks, read from the settings on first use and saved on every change.
type dispatchBook struct {
	mu     sync.Mutex
	loaded bool
	tasks  []dispatchTask
}

// dispatched are the tasks kept (a copy). A read that fails is tried again by the next call; meanwhile the tasks of
// this process are still known.
func (s *Service) dispatched(ctx context.Context) []dispatchTask {
	b := &s.dispatch
	b.mu.Lock()
	defer b.mu.Unlock()
	s.loadDispatched(ctx)
	return slices.Clone(b.tasks)
}

// dispatchSettingReader reads one settings row. The dispatch book is the only writer of dispatchSettingKey; the
// read-only weekly report reads the same record through storedDispatched rather than naming the key itself.
type dispatchSettingReader interface {
	Setting(ctx context.Context, key string, dst any) (bool, error)
}

// storedDispatched decodes the persisted dispatch records straight from a store, without the process book's
// in-memory additions. It is the query the weekly readout uses for the stored history.
func storedDispatched(ctx context.Context, st dispatchSettingReader) ([]dispatchTask, error) {
	var saved []dispatchTask
	if _, err := st.Setting(ctx, dispatchSettingKey, &saved); err != nil {
		return nil, err
	}
	return saved, nil
}

// loadDispatched reads the saved tasks once, before those this process added; the book's lock is held.
func (s *Service) loadDispatched(ctx context.Context) {
	b := &s.dispatch
	st := s.store()
	if b.loaded || st == nil {
		return
	}
	saved, err := storedDispatched(ctx, st)
	if err != nil {
		s.logf("dispatch: the saved tasks could not be read: %v", err)
		return
	}
	b.tasks, b.loaded = append(saved, b.tasks...), true
}

// addDispatched records t, dropping tasks older than dispatchKeep and all but the newest dispatchKeepMost.
func (s *Service) addDispatched(ctx context.Context, t dispatchTask) {
	b := &s.dispatch
	b.mu.Lock()
	defer b.mu.Unlock()
	s.loadDispatched(ctx)
	kept := b.tasks[:0]
	for _, old := range b.tasks {
		if t.At.Sub(old.At) < dispatchKeep {
			kept = append(kept, old)
		}
	}
	kept = append(kept, t)
	if n := len(kept) - dispatchKeepMost; n > 0 {
		kept = kept[n:]
	}
	b.tasks = kept
	st := s.store()
	if st == nil || !b.loaded {
		return // no database, or its tasks are not read yet: saving now would drop them
	}
	if err := st.PutSetting(ctx, dispatchSettingKey, b.tasks); err != nil {
		s.logf("dispatch: the task %s on %s was not saved: %v", short(t.Session), t.Machine, err)
	}
}

// canonical is machine's id as the manager keeps it.
func (s *Service) canonical(machine string) string {
	if s.devs != nil {
		return s.devs.Canonical(machine)
	}
	return machine
}

// dispatchTool runs one of the dispatch tools for agent session on machine.
func (s *Service) dispatchTool(ctx context.Context, machine, session, name string, args json.RawMessage) proto.ToolResult {
	if !s.hello(ctx).Agents.Dispatch.On() {
		return proto.TextResult("handing tasks to other computers is switched off (agents.dispatch.enabled in manager.json); do the work here", true)
	}
	if session == "" {
		return proto.TextResult("Persona cannot tell which agent is calling: this computer's node may be older than the hub (update it), "+
			"or this agent does not run in a pane Persona follows", true)
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	machine = s.canonical(machine)
	var res string
	var err error
	if name == "dispatch_start" {
		if err := s.guardRefusal(ctx, machine, session, "agent_start"); err != nil {
			return proto.TextResult(err.Error(), true)
		}
		res, err = s.dispatchStart(ctx, machine, session, args, time.Now())
	} else {
		res, err = s.dispatchRead(ctx, machine, session, args)
	}
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	return proto.TextResult(res, false)
}

// dispatchStart starts a new agent on another computer for agent machine/session and records it as that agent's.
func (s *Service) dispatchStart(ctx context.Context, machine, session string, args json.RawMessage, now time.Time) (result string, resultErr error) {
	var a assistantwire.DispatchStartArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %v", err)
	}
	a.Normalize()
	if a.Machine == "" || a.Cwd == "" || a.Prompt == "" {
		return "", errors.New("machine, cwd and prompt are required; nothing was started")
	}
	normToolEnv, err := proto.SanitizeToolEnv(a.ToolEnv)
	if err != nil {
		return "", fmt.Errorf("tool_env: %v; nothing was started", err)
	}
	if strings.EqualFold(a.Machine, "auto") {
		from, ok := s.machineByName(ctx, machine)
		if !ok {
			return "", errors.New("the calling computer is unknown; nothing was started")
		}
		// Keep Machine empty ("auto") so same-OS reroute checks do not pin an automatic dispatch to the caller's OS.
		task := PlanTask{Cwd: a.Cwd, Launcher: a.Launcher, Tier: a.Tier}
		task.Model, task.Effort, task.Runtime, task.Channel, task.Speed, task.Capability = a.Model, a.Effort, a.Runtime, a.Channel, a.Speed, a.Capability
		task.PlacementConstraints = a.PlacementConstraints
		if err := s.normalizePlacementConstraints(ctx, &task); err != nil {
			return "", fmt.Errorf("placement_constraints: %v; nothing was started", err)
		}
		suitable := func(alt Device) bool {
			return s.admissionRerouteCompatible(ctx, task, from, alt, s.models().StartLauncher(ctx, a.Launcher))
		}
		alt, ok := s.recommendMachine(placementrank.WithManifestConstraints(ctx, task.PlacementConstraints), machine, suitable, placementrank.TaskWorkload(task.PlacementConstraints))
		if !ok {
			return "", errors.New("no available computer can take this task with its directory and launcher; nothing was started")
		}
		a.Machine = alt.ID
		a.Cwd = proto.ExpandHome(s.rerouteCwd(ctx, task, from, alt), alt.Home)
	}
	inventory, readErr := s.deviceInventoryWithErr(ctx)
	if readErr != nil {
		return "", startfailure.BeforeDispatch(readErr)
	}
	am, ok := machineNamed(inventory.Devices, a.Machine)
	if !ok {
		return "", fmt.Errorf("unknown computer %q (computers: %s); nothing was started", a.Machine, assistantwire.MachineIDs(inventory.Devices))
	}
	if s.canonical(am.ID) == machine {
		return "", errors.New("that is the computer you run on: use your own in-session subagents for work here; nothing was started")
	}
	// The start is detached from the calling turn, as agent_start's is: a computer waking up can take minutes.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
	defer cancel()
	a.Cwd = proto.ExpandHome(a.Cwd, am.Home)
	source := a2aRef{machine, session}
	launch := a2aLaunch{
		CWD: a.Cwd, Launcher: a.Launcher, Runtime: a.Runtime,
		Channel: a.Channel, Model: a.Model, Effort: a.Effort,
		Speed: a.Speed, Capability: a.Capability,
		Tier: a.Tier, Branch: a.Worktree.Branch, Title: clip(oneLine(a.Prompt), 100),
	}
	callerCeiling, callerCeilingSource := s.callerCapabilityCeiling(ctx, machine, session)
	launch.CallerCeiling, launch.CallerCeilingSource = callerCeiling, callerCeilingSource
	var resolved assistantwire.ResolvedLaunchWire
	var fit models.StartAgent
	var refused error
	if !s.dispatchRetry(sctx, source, string(a.MessageID)) {
		var rerr error
		resolved, _, rerr = s.models().ResolveLaunch(sctx, models.LaunchResolveReq{
			Draft:   assistantwire.LaunchDraftInput{Machine: am.ID, Workdir: a.Cwd, Branch: launch.Branch, Preset: launch.Tier, Runtime: launch.Runtime, Channel: launch.Channel, Launcher: launch.Launcher, Model: launch.Model, Effort: launch.Effort, Speed: launch.Speed, Capability: launch.Capability},
			DraftFn: launchadapt.DraftFromDispatchStart, EntryPoint: "dispatch_start", Target: &am, RequireCompatibleEffort: true,
			OutAgent:               &fit,
			Caller:                 assistantwire.LaunchCallerInput{Ceiling: callerCeiling, CeilingSource: callerCeilingSource, ParentMachine: machine, ParentSession: session, Outbound: "allowed"},
			IgnorePresetPermission: true, AllowUnlistedExplicitLauncher: true, AllowManagedAgyReadonly: true, FailClosedReadonly: true, InheritFullAccessOverBareWorkspace: s.callerRestrictions(ctx, s.canonical(machine), session) == (callerRestrictions{}),
		})
		if rerr != nil {
			var re *rpc.Error
			if errors.As(rerr, &re) && re.Code == "readonly_unsupported" {
				refused = rerr
			} else {
				refused = fmt.Errorf("%w; nothing was started", rerr)
			}
		} else {
			launch.Resolved = &resolved
		}
	}
	tracker, existing, err := s.admitDispatchA2A(sctx, source, s.canonical(am.ID), string(a.MessageID), a.Prompt, launch, now, refused, dispatchlimit.SurfaceDispatch)
	if err != nil {
		return "", err
	}
	if existing {
		return dispatchA2AResult(tracker.Task, fmt.Sprintf("Task %s on %s: %s.", tracker.Task.TargetSession, am.Name, dispatchA2AStatus(tracker.Task))), nil
	}
	var started proto.Session
	attempted := false
	finished := false
	var startErr error
	defer func() {
		if finished {
			return
		}
		if startErr == nil {
			startErr = resultErr
		}
		s.finishDispatchA2A(sctx, tracker, started, attempted, startErr)
	}()
	from := prompts.DispatchTask{Prompt: a.Prompt, Autonomous: s.autonomousOrchestration(ctx)}
	if fm, ok := s.machineByName(ctx, machine); ok {
		from.FromMachine = fm.Name
	}
	if c, ok := s.session(ctx, machine, session); ok {
		from.From = agentLabel(c)
	}
	title := localTabName(a.Prompt)
	params := map[string]any{"cwd": a.Cwd, "tab_name": title, "title": title, "title_placeholder": true,
		"prompt": s.withCloseoutBrief(sctx, am.ID, prompts.RenderDispatchTask(from), false)}
	if len(normToolEnv) > 0 {
		params["tool_env"] = maps.Clone(normToolEnv)
	}
	if resolved.Runtime == "" && launch.Resolved != nil {
		resolved = *launch.Resolved
	}
	s.models().ApplyResolvedToParams(sctx, resolved, params, fit)
	if resolved.Capability != "readonly" && resolved.Sources.Capability != "explicit" && dispatchcap.Covers(callerCeiling, "full") {
		delete(params, "permission_mode")
		dispatchAllowAll(sctx, s, am, cmp.Or(resolved.LegacyLauncher, a.Launcher), params)
	}
	if tracker != nil {
		task := tracker.Task
		first := task.Events[0]
		first.Text = params["prompt"].(string)
		params["prompt"] = a2aPrompt(task, &first, source, string(s.lang(sctx)), s.a2aLaunchExecutable(sctx, am, params))
		params["session_id"] = task.TargetSession
		params["client_msg_id"] = a2aDeliveryID(task.ID, 1)
		params["message_source"] = a2aMessageSource(source)
	}
	ct := s.autonomyEngine().PropagateTaint(ctx, s.canonical(machine), session, nil, a.Prompt, nil, "", true, now)
	if tracker != nil && tracker.Task.ContentTaint.Active() {
		ct = tracker.Task.ContentTaint
	}
	s.autonomyEngine().PutContentTaint(params, ct)
	note := ""
	if branch := launch.Branch; branch != "" {
		wt, err := s.newWorktree(sctx, am.ID, a.Cwd, branch)
		if err != nil {
			return "", fmt.Errorf("the worktree on branch %s was not made, nothing was started: %w", branch, err)
		}
		a.Cwd = wt.Path
		params["cwd"], params["workspace_id"] = wt.Path, wt.WorkspaceID
		note = fmt.Sprintf(" It runs in a new worktree on branch %s.", wt.Branch)
	}
	if launch.Tier != "" && resolved.Runtime != "" {
		note += fmt.Sprintf(" Preset %s: runs on %s.", launch.Tier,
			models.ModelTier{Launcher: cmp.Or(resolved.LegacyLauncher, resolved.Runtime), Model: resolved.EffectiveModel(), Effort: resolved.Effort, Speed: resolved.Speed}.Runs())
	}
	if rn := models.FormatLaunchNotices(resolved, s.lang(sctx)); rn != "" {
		note += " " + rn
	}
	s.setPlanThen(ctx, am.ID, params, resolved.Capability)
	decision := newPlacement(am.ID, "report")
	if tracker != nil {
		decision.TaskID = tracker.Task.ID
	}
	sctx = context.WithValue(sctx, placementBindKey{}, decision)
	attempted = true
	custody := launchCustodyMeta{ParentMachine: machine, ParentSession: session, Origin: proto.SubagentOriginDispatch}
	if tracker != nil {
		custody.A2ATaskID = tracker.Task.ID
	}
	started, startErr = s.startResolved(sctx, resolved, params, custody)
	if startErr != nil {
		switch {
		case errors.Is(startErr, apierr.ErrOffline):
			return "", fmt.Errorf("%s is offline; nothing was started", am.Name)
		case startResultUnknown(startErr) || sendUnknown(startErr):
			if tracker != nil {
				return "", fmt.Errorf("%s has not confirmed the start of A2A task %s. Check that task before starting another Agent", am.Name, tracker.Task.ID)
			}
			return "", fmt.Errorf("%s did not answer the start in time: an agent may or may not have started there, and it is "+
				"not recorded as yours. Tell the user instead of starting it again", am.Name)
		}
		return "", fmt.Errorf("the start on %s failed: %w", am.Name, startErr)
	}
	started.Cwd = cmp.Or(started.Cwd, a.Cwd)
	s.autonomyEngine().SetSessionContentTaint(s.canonical(am.ID), started.SessionID, ct, now)
	s.finishDispatchA2A(sctx, tracker, started, true, nil)
	finished = true
	title = s.nameStartedAgent(sctx, am.ID, started, title)
	s.agentNaming().NameAgentTabLater(agentnaming.TabNameStart(am.ID, started, title, a.Prompt))
	if tracker == nil {
		s.addDispatched(ctx, dispatchTask{FromMachine: machine, FromSession: session, Machine: s.canonical(am.ID),
			Session: started.SessionID, Cwd: a.Cwd, Title: title, At: now})
		s.recordSubagentLink(s.canonical(am.ID), started.SessionID, machine, session, proto.SubagentOriginDispatch)
	}
	s.logf("dispatch %s/%s -> %s/%s in %s", machine, short(session), am.ID, short(started.SessionID), a.Cwd)
	child := started
	if id := s.superviseDispatched(ctx, am, child, a.Prompt, cmp.Or(from.From, short(session)), cmp.Or(from.FromMachine, machine), machine, session); id != "" {
		decision.TaskID = id
		s.savePlacement(ctx, decision)
	}
	if tracker != nil {
		return fmt.Sprintf("Started on %s in %s: session %s.%s A2A task %s. Questions and results will be delivered to this session. Read details with dispatch_read or a2a_get.",
			am.Name, a.Cwd, started.SessionID, note, tracker.Task.ID), nil
	}
	return fmt.Sprintf("Started on %s in %s: session %s.%s It works on its own and the user can watch it in the apps. "+
		"Read its state and final reply with dispatch_read (session_id %s, wait_seconds up to 50).",
		am.Name, a.Cwd, started.SessionID, note, started.SessionID), nil
}

// dispatchState checks the computer before its session. Only a listed done or idle session is known to have stopped.
func (s *Service) dispatchState(ctx context.Context, t dispatchTask, now time.Time) string {
	if t.a2a != nil {
		return dispatchA2AStatus(t.a2a)
	}
	computer := s.computerState(t.Machine)
	switch computer.state {
	case standingComputerRemoved:
		return "computer removed"
	case standingComputerOffline:
		return "computer offline"
	case standingListUnknown:
		return "not read"
	}
	c, found, err := s.sessionNow(ctx, t.Machine, t.Session)
	switch {
	case errors.Is(err, ErrNoDevice):
		return "computer removed"
	case err != nil:
		return "not read"
	case !found && now.Sub(t.At) < dispatchStartGrace:
		return "working"
	case !found && !computer.listed:
		return "not read"
	case !found:
		return "not listed"
	}
	switch c.Status {
	case proto.StatusWorking:
		return "working"
	case proto.StatusBlocked:
		return "waiting for the user"
	case proto.StatusInterrupted, proto.StatusOffline:
		return "interrupted"
	case proto.StatusIdle, proto.StatusDone:
		return "stopped"
	default:
		return "state unknown"
	}
}

func (s *Service) dispatchWorking(ctx context.Context, t dispatchTask, now time.Time) bool {
	return s.dispatchState(ctx, t, now) == "working"
}

// dispatchRead answers agent machine/session about the tasks it dispatched: all of them and the computers there
// are, or one task's state and last turn, after waiting for it to stop when asked.
func (s *Service) dispatchRead(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	var a struct {
		SessionID   string `json:"session_id"`
		WaitSeconds int    `json:"wait_seconds"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("arguments: %v", err)
	}
	tasks, _, err := s.dispatchTasks(ctx, a2aRef{machine, session})
	if err != nil {
		return "", err
	}
	var mine []dispatchTask
	for _, t := range tasks {
		if t.FromMachine == machine && t.FromSession == session {
			mine = append(mine, t)
		}
	}
	id := strings.TrimSpace(a.SessionID)
	if id == "" {
		return s.dispatchOverview(ctx, machine, mine), nil
	}
	var found []dispatchTask
	for _, t := range mine {
		if t.Session == id || len(id) >= 8 && strings.HasPrefix(t.Session, id) || t.a2a != nil && t.a2a.ID == id {
			found = append(found, t)
		}
	}
	if len(found) != 1 {
		return "", fmt.Errorf("no task %s among those you dispatched (dispatch_read with no arguments lists them)", id)
	}
	t := found[0]
	wait := min(time.Duration(max(a.WaitSeconds, 0))*time.Second, dispatchWaitMost)
	if t.a2a != nil {
		return s.readDispatchA2A(ctx, a2aRef{machine, session}, t.a2a, wait)
	}
	state := s.dispatchState(ctx, t, time.Now())
	for deadline := time.Now().Add(wait); state == "working" && time.Now().Before(deadline); {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(dispatchPoll):
		}
		state = s.dispatchState(ctx, t, time.Now())
	}
	name := t.Machine
	if m, ok := s.machineByName(ctx, t.Machine); ok {
		name = m.Name
	}
	head := fmt.Sprintf("Task %s on %s (%s): %s.", t.Session, name, t.Cwd, state)
	switch state {
	case "working":
		head += " Its turn is not over: what follows is not its result yet. Call again with wait_seconds."
	case "stopped":
		head += " Its last reply below is its result."
	case "waiting for the user":
		head += " It asked the user something and goes on once they answer in the apps."
	case "computer offline":
		return head + " " + name + " is offline now: its state and last reply cannot be read until it is connected again.", nil
	case "computer removed":
		return head + " " + name + " is no longer one of the computers this Persona manages: nothing can be read there.", nil
	case "not listed":
		return head + " The session is no longer in " + name + "'s list; its last reply was not read this time; state unknown.", nil
	case "not read":
		return head + " Its state could not be read this time, so it is unknown; read it again later.", nil
	case "state unknown":
		head += " Persona cannot tell whether its turn is over: the last reply below may not be its result."
	}
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := s.call(ctx, t.Machine, DeviceSessionItems, map[string]any{"session_id": t.Session, "turns": 1}, &res); err != nil {
		return "", fmt.Errorf("%s Its transcript could not be read: %w", head, err)
	}
	return transcriptText(head, sessionLink(s.webBase(ctx), t.Machine, t.Session, false), res.Items), nil
}

// dispatchOverview lists the computers a task can go to from machine, each with the Agent presets it can start
// (dispatch_start's tier), and the calling agent's tasks.
func (s *Service) dispatchOverview(ctx context.Context, machine string, mine []dispatchTask) string {
	var b strings.Builder
	b.WriteString("Computers a task can go to:\n")
	inventory, readErr := s.deviceInventoryWithErr(ctx)
	_, durableErr := s.a2aStore()
	cfg := s.a2aConfig(ctx)
	var targets, online []Device
	if readErr != nil {
		b.WriteString("- computer status unavailable; retry the check later\n")
		inventory.Devices = nil
	}
	for _, m := range inventory.Devices {
		if s.canonical(m.ID) == machine ||
			durableErr == nil && !s.a2aMachineAllowed(ctx, cfg, s.canonical(m.ID)) {
			continue
		}
		targets = append(targets, m)
		if m.Online || m.Reachable {
			online = append(online, m)
		}
	}
	presets := s.models().PresetsOn(ctx, online)
	for _, m := range targets {
		fmt.Fprintf(&b, "- %s (id %s): %s, %s\n", m.Name, m.ID, assistantwire.ConnectionState(m), cmp.Or(m.Home, "home not reported"))
		models.WritePresets(&b, presets, m.ID)
	}
	if readErr == nil && len(targets) == 0 {
		b.WriteString("- none: no other computer is connected\n")
	}
	b.WriteString("\nTasks you dispatched:\n")
	if len(mine) == 0 {
		b.WriteString("- none\n")
	}
	now := time.Now()
	for _, t := range mine {
		fmt.Fprintf(&b, "- %s on %s (%s): %s", t.Session, t.Machine, t.Cwd, s.dispatchState(ctx, t, now))
		if t.Title != "" {
			fmt.Fprintf(&b, " · %s", t.Title)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// superviseDispatched makes dispatched session c on am a supervised task, as agent_supervise makes one (adoptAgent): a
// todo whose notes say which agent handed it out, its card in its supervisor's feed, and the supervision messages and
// task_review of any task that conversation hands out. The supervisor is the conversation the calling agent
// (callerMachine/callerSession) answers to on its custody chain when that conversation supervises its own work (a
// space's or side conversation, a lead), else the main conversation. The calling agent still reads the result with
// dispatch_read. Without a supervisor, or when the todo cannot be made, the task runs untracked as before; the start
// itself has succeeded either way.
func (s *Service) superviseDispatched(ctx context.Context, am Device, c proto.Session, prompt, from, fromMachine, callerMachine, callerSession string) string {
	main := s.settings(ctx).Main
	if chain, ok := s.custodyChain(ctx, callerMachine, callerSession); ok {
		for _, l := range custodyadapt.Levels(chain) { // the nearest conversation, past the agents that started the caller
			if l.Machine == "" && l.Session != "" {
				if l.Session != main && (s.supervisionRoleOf(ctx, l.Session).IsLeader() || s.liveSideSupervisor(ctx, l.Session)) {
					main = l.Session
				}
				break
			}
		}
	}
	if main == "" || c.SessionID == "" {
		return ""
	}
	notes := i18n.T(s.lang(ctx), "assistant-tasks.dispatch_notes", i18n.Args{"from": from,
		"from_machine": fromMachine, "machine": am.Name, "cwd": c.Cwd}) + "\n\n" + prompt
	todo, made, err := s.adoptAgent(context.WithoutCancel(ctx), main, am, c, "", prompt, notes, nil, 0, false)
	if err != nil {
		s.logf("dispatch %s on %s: task: %v", short(c.SessionID), am.ID, err)
		return ""
	}
	if made {
		s.taskCard(ctx, main, todo.ID, "")
	}
	return todo.ID
}

// dispatchAllowAll starts a dispatched Agent, a supervised task's (superviseDispatched), in Allow all as agent_start
// and a planned task start theirs (launcher_fit.go allowAll; docs/assistant/unified-entry.md "Permissions": Claude-family
// launchers always start in bypassPermissions): without it a Claude Code child took its computer's default mode and
// stopped at its first tool approval. A mode Model configuration's agent.new binding names stays. The launcher is only
// looked up here: the start keeps the one it was given, and a launcher fitLauncher would refuse or replace, or one it
// cannot tell, keeps the computer's default.
func dispatchAllowAll(ctx context.Context, s *Service, am Device, launcher string, params map[string]any) {
	if mode, _ := params["permission_mode"].(string); mode != "" {
		return
	}
	probe := maps.Clone(params)
	_, fit, err := s.models().FitLauncher(ctx, am, models.StartPick{Launcher: strings.TrimSpace(launcher)}, probe)
	if err != nil || probe["launcher"] != params["launcher"] || !fit.AllowAll() || fit.StartMode(proto.ModeBypass) == "" {
		return
	}
	params["permission_mode"] = "bypassPermissions"
}
