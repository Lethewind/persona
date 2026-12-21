// Backfill of resume commands for Persona-started agents already running in
// herdr after a node restart or an older node. This is the execution-domain
// half of the node's backfillResume: the planning pass over host.Agent rows,
// the new-server recheck and the background settings/report work. The Node
// supplies session-state views, layout/tab marks and the Claude settings
// builders through BackfillDeps. Faithful move; ordering and timing unchanged.

package herdr

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// PersonaTabToken is the pane token marking a Persona-opened tab.
const PersonaTabToken = "persona_tab"

// backfillState is the session-state subset backfill reads. The exported
// BackfillState alias exposes it to the node adapter without adding a counted
// exported record (the concrete struct is unexported).
type backfillState struct {
	PersonaTab             bool
	Pane                   string
	Launcher               string
	Model                  string
	ModelEffort            string
	AppMode                string
	AppModeExplicit        bool
	DispatchReadonly       bool
	PlanThen               string
	ConfigDir              string
	Cwd                    string
	TaskInstructionFile    string
	TaskInstructions       string
	TaskInstructionChannel string
	MCPPolicy              *MCPPolicy
	StartedAt              time.Time
}

// BackfillState is the node's sessionState view for backfill (alias).
type BackfillState = backfillState

// BackfillDeps extends ResumeDeps with the backfill state and settings seams.
type BackfillDeps interface {
	ResumeDeps

	// BackfillClaudeMode applies the node-owned read-only/explicit rule to a
	// backfilled Claude mode (enforced read-only maps to default; a non-explicit
	// legacy record stays empty). Injected so this core never imports node.
	BackfillClaudeMode(appMode string, explicit, readonly, valid bool) string
	// StateView reads one persisted session state.
	StateView(id string) (BackfillState, bool)
	// PaneSession is n.panes[pane] (the bound session id).
	PaneSession(pane string) string
	// LayoutTabTokens maps pane id -> persona_tab token from the herdr layout.
	// Called with LockNode held.
	LayoutTabTokens() map[string]string
	// TabMark reports a pending server-scoped tab mark for pane. Called with
	// LockNode held.
	TabMark(pane string) (id string, exists bool)

	OtherSession(a host.Agent) string
	LauncherAgentType(name string) string

	ClaudeStartSettings(ctx context.Context, launcher, kind, cwd string, profile ...string) (settings, hooks string)
	ClaudePowerShellStartSettings(ctx context.Context, launcher, cwd, settings string) (string, error)
	ClaudeModelArg(launcher, model string) string
	ClaudeLoadsPlugins(ctx context.Context) bool
	LiveRepliesPlugin(hooks string) string
	ApplySpaceClaudeLaunch(ctx context.Context, launcher, cwd, settings string, dirs []string) (string, []string, error)
	ClaudeReadonlyStartSettings(settings string) (string, error)
	RestorePersonaTab(ctx context.Context, h ResumeReporter, pane, id string)
}

// AgyAgent is the Antigravity CLI agent kind.
const AgyAgent = "agy"

// AgyBackfillMode returns the persisted mode for an agy pane; non-agy kinds and
// legacy empty records stay empty (no escalation).
func AgyBackfillMode(kind, mode string) string {
	if kind != AgyAgent {
		return ""
	}
	return mode
}

// ClaudeBackfillModeRule is the node-owned Claude mode rule the backfill kind
// dispatch delegates to (the read-only/explicit gate lives in node/secgate).
type ClaudeBackfillModeRule func(appMode string, explicit, readonly, valid bool) string

// BackfillMode is the permission mode a backfilled agent resumes in. modeValid
// reports whether the persisted AppMode is a known mode; claudeMode applies the
// node's Claude rule, injected so the core depends on no node package.
func BackfillMode(kind, appMode string, explicit, readonly, modeValid bool, claudeMode ClaudeBackfillModeRule) string {
	switch kind {
	case "claude", "":
		return claudeMode(appMode, explicit, readonly, modeValid)
	case "cursor":
		return appMode
	}
	return AgyBackfillMode(kind, appMode)
}

// backfillModeDeps resolves the Claude rule through BackfillDeps at in-core call sites.
func backfillModeDeps(d BackfillDeps, kind, appMode string, explicit, readonly, modeValid bool) string {
	return BackfillMode(kind, appMode, explicit, readonly, modeValid, d.BackfillClaudeMode)
}

// BackfillPlanThen is a Claude's PlanThen for its resume, "" otherwise.
func BackfillPlanThen(kind, planThen string, readonly bool) string {
	if kind != "claude" && kind != "" || readonly {
		return ""
	}
	return planThen
}

// CodexKeptTaskInstructions returns the task instructions a codex resume keeps
// (-c), only for a codex-channel instruction.
func CodexKeptTaskInstructions(channel, text string) string {
	if channel == "codex" {
		return text
	}
	return ""
}

type backfillTodo struct {
	pane string
	id   string
	st   BackfillState
	kind string
	agy  string
}

type backfillHeld struct{ pane, server string }
type backfillTabMark struct{ pane, id string }

// Backfill plans and runs the resume backfill for the given running agents.
// h is the resolved classic herdr reporter. isCursorID classifies Cursor ids.
func Backfill(d BackfillDeps, agents []host.Agent, h ResumeReporter, isCursorID func(string) bool) {
	var work []backfillTodo
	var recheck []backfillHeld
	var reports []string
	var tabMarks []backfillTabMark
	agyByPane := map[string]string{}
	for _, a := range agents {
		if a.Agent == "agy" && a.PaneID != "" && host.ParsePane(a.PaneID).Kind == host.Herdr {
			agyByPane[a.PaneID] = d.AgyConversation(d.OtherSession(a), a.PaneID)
		}
	}
	d.LockNode()
	paneTabToken := d.LayoutTabTokens()
	wantTabMark := func(a host.Agent, id string, st BackfillState) {
		if !st.PersonaTab || st.Pane != a.PaneID {
			return
		}
		tok := a.Tokens[PersonaTabToken]
		if tok == "" {
			tok = paneTabToken[a.PaneID]
		}
		if tok == id {
			return
		}
		if m, pending := d.TabMark(a.PaneID); pending && m == id {
			return // already tracked for periodic reconciliation
		}
		tabMarks = append(tabMarks, backfillTabMark{pane: a.PaneID, id: id})
	}
	for _, a := range agents {
		if a.PaneID == "" || host.ParsePane(a.PaneID).Kind != host.Herdr {
			continue
		}
		id := d.PaneSession(a.PaneID)
		if id == "" {
			id = a.SessionID()
		}
		var agy string
		if a.Agent == "agy" {
			id = d.OtherSession(a)
			agy = agyByPane[a.PaneID]
		} else if a.Agent == "cursor" {
			if id == "" {
				id = d.OtherSession(a)
			}
			if !isCursorID(id) && id != d.OtherSession(a) {
				continue
			}
		} else if !ValidID(id) {
			continue
		}
		if spec, ok := d.Launches()[a.PaneID]; ok && spec.ID == id {
			if st, has := d.StateView(id); has {
				wantTabMark(a, id, st)
			}
			if spec.Agent == "agy" && spec.AgyConversation != agy {
				spec.AgyConversation, spec.Server = agy, ""
				d.Launches()[a.PaneID] = spec
				reports = append(reports, a.PaneID)
				continue
			}
			if spec.Server != "" {
				recheck = append(recheck, backfillHeld{a.PaneID, spec.Server})
			}
			continue
		}
		st, ok := d.StateView(id)
		if !ok || st.Launcher == "" {
			continue // not started by Persona (the user's own agent)
		}
		wantTabMark(a, id, st)
		kind := a.Agent
		if kind == "" {
			kind = d.LauncherAgentType(st.Launcher)
		}
		if kind == "" {
			kind = "claude"
		}
		d.EnsureLaunches()
		d.Launches()[a.PaneID] = Launch{
			Agent: kind, Launcher: st.Launcher, Model: st.Model, Effort: st.ModelEffort,
			Mode:     backfillModeDeps(d, kind, st.AppMode, st.AppModeExplicit, st.DispatchReadonly, d.ValidModes(st.AppMode, "") == nil),
			PlanThen: BackfillPlanThen(kind, st.PlanThen, st.DispatchReadonly), DispatchReadonly: st.DispatchReadonly,
			ID: id, AgyConversation: agy, TaskInstructions: CodexKeptTaskInstructions(st.TaskInstructionChannel, st.TaskInstructions),
			TaskInstructionFile: st.TaskInstructionFile, Cwd: st.Cwd, MCPPolicy: CloneMCPPolicy(st.MCPPolicy),
		} // claimed: once
		work = append(work, backfillTodo{pane: a.PaneID, id: id, st: st, kind: kind, agy: agy})
	}
	d.UnlockNode()

	var moved []string
	if len(recheck) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		for _, r := range recheck {
			if s := h.ServerID(ctx, host.ParsePane(r.pane)); s != "" && s != r.server {
				moved = append(moved, r.pane)
			}
		}
		cancel()
		d.LockNode()
		for _, pane := range moved { // claimed: a refresh while the report is out does not send another
			if cur, ok := d.Launches()[pane]; ok {
				cur.Server = ""
				d.Launches()[pane] = cur
			}
		}
		d.UnlockNode()
	}
	if len(work) == 0 && len(moved) == 0 && len(reports) == 0 && len(tabMarks) == 0 {
		return
	}
	d.WaitAdd(1)
	go func() {
		defer d.WaitDone()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		marked := map[string]bool{}
		for _, tm := range tabMarks {
			marked[tm.pane] = true
			d.RestorePersonaTab(ctx, h, tm.pane, tm.id)
		}
		for i, pane := range append(moved, reports...) {
			d.LockNode()
			spec, ok := d.Launches()[pane]
			d.UnlockNode()
			if ok {
				if i < len(moved) {
					d.Logf("herdr resume: %s (%s) is on a new herdr server: its resume command again", pane, spec.ID)
					if !marked[pane] {
						if st, has := d.StateView(spec.ID); has && st.PersonaTab && st.Pane == pane {
							d.RestorePersonaTab(ctx, h, pane, spec.ID)
						}
					}
				}
				ReportResume(d, ctx, h, pane, spec)
			}
		}
		for _, w := range work {
			var spec Launch
			if w.kind == "claude" || w.kind == "" {
				var profile []string
				if w.st.ConfigDir != "" {
					profile = []string{w.st.ConfigDir}
				}
				managed := d.IsManagedLauncher(w.st.Launcher)
				refuse := func(what string, err error) {
					d.Logf("herdr resume: %s: %v", what, err)
					if d.HookConfigured() && managed {
						_ = h.PaneReportResume(ctx, host.ParsePane(w.pane), ResumeSource, "claude", w.id, d.RefuseBareResumeArgv())
					}
				}
				settings, hooks := d.ClaudeStartSettings(ctx, w.st.Launcher, "claude", w.st.Cwd, profile...)
				settings, policyErr := d.ClaudePowerShellStartSettings(ctx, w.st.Launcher, w.st.Cwd, settings)
				if policyErr != nil {
					refuse("Claude shell policy could not be prepared", policyErr)
					continue
				}
				spec = Launch{
					Agent: w.kind, Launcher: w.st.Launcher, ConfigDir: w.st.ConfigDir, Settings: settings, Hooks: hooks,
					Display: d.LiveRepliesPlugin(hooks), TaskInstructionFile: w.st.TaskInstructionFile,
					Model: d.ClaudeModelArg(w.st.Launcher, w.st.Model), Effort: w.st.ModelEffort, Plugins: d.ClaudeLoadsPlugins(ctx),
					ID: w.id, Mode: backfillModeDeps(d, w.kind, w.st.AppMode, w.st.AppModeExplicit, w.st.DispatchReadonly, d.ValidModes(w.st.AppMode, "") == nil),
					PlanThen: BackfillPlanThen(w.kind, w.st.PlanThen, w.st.DispatchReadonly), DispatchReadonly: w.st.DispatchReadonly,
					Cwd: w.st.Cwd, MCPPolicy: CloneMCPPolicy(w.st.MCPPolicy),
				}
				var spaceErr error
				spec.Settings, spec.AdditionalDirs, spaceErr = d.ApplySpaceClaudeLaunch(ctx, w.st.Launcher, w.st.Cwd, spec.Settings, spec.AdditionalDirs)
				if spaceErr != nil {
					refuse("Space isolation could not be restored for "+w.id, spaceErr)
					continue
				}
				if spec.DispatchReadonly && spec.Hooks == "" {
					if settings, roErr := d.ClaudeReadonlyStartSettings(spec.Settings); roErr != nil {
						refuse("readonly hook settings could not be prepared for "+w.id, roErr)
						continue
					} else {
						spec.Settings = settings
					}
				}
			} else {
				spec = Launch{
					Agent: w.kind, Launcher: w.st.Launcher, Model: w.st.Model, Effort: w.st.ModelEffort,
					Mode: backfillModeDeps(d, w.kind, w.st.AppMode, w.st.AppModeExplicit, w.st.DispatchReadonly, d.ValidModes(w.st.AppMode, "") == nil),
					ID:   w.id, AgyConversation: w.agy,
					TaskInstructions: CodexKeptTaskInstructions(w.st.TaskInstructionChannel, w.st.TaskInstructions),
				}
			}
			d.LockNode()
			if cur, ok := d.Launches()[w.pane]; !ok || cur.ID != w.id || cur.AgyConversation != w.agy {
				d.UnlockNode()
				continue // moved on meanwhile (a start, a SessionStart)
			}
			d.Launches()[w.pane] = spec
			d.UnlockNode()
			ReportResume(d, ctx, h, w.pane, spec)
		}
	}()
}
