// Backfill of resume commands for Persona-started agents already running in
// herdr after a node restart or an older node: which panes still need one,
// which were reported to a server that is gone, and which Claudes drifted out
// of their directory. The node reads the rows and runs the plan; the claims and
// the rules are here.

package herdr

import (
	"cmp"
	"context"
	"iter"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// PersonaTabToken is the pane token marking a Persona-opened tab.
const PersonaTabToken = "persona_tab"

// backfillState is the session-state subset backfill reads. The exported
// BackfillState alias exposes it to the node without adding a counted
// exported record (the concrete struct is unexported).
type backfillState struct {
	PersonaTab             bool
	Pane                   string
	Launcher               string
	Model                  string
	ModelEffort            string
	AppMode                string
	AppModeExplicit        bool
	AppModeValid           bool // AppMode is a mode the node knows
	DispatchReadonly       bool
	Visitor                bool
	SkipLiveReplies        bool
	PlanThen               string
	ConfigDir              string
	Cwd                    string
	TaskInstructionFile    string
	TaskInstructions       string
	TaskInstructionChannel string
	MCPPolicy              *recordwire.MCPPolicy
	StartedAt              time.Time
}

// BackfillState is the node's sessionState view for backfill (alias).
type BackfillState = backfillState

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

// BackfillMode is the permission mode a backfilled agent resumes in. modeValid
// reports whether the persisted AppMode is a known mode.
func BackfillMode(kind, appMode string, explicit, readonly, modeValid bool) string {
	switch kind {
	case "claude", "":
		return record.BackfillClaudeMode(appMode, explicit, readonly, modeValid)
	case "cursor":
		return appMode
	case "codex":
		if appMode == proto.ModePlan {
			return appMode
		}
		return ""
	}
	return AgyBackfillMode(kind, appMode)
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

// AgyCompanion is the companion row (agy-<conversation>) a Persona-started agy pane in mode still needs, so continuing
// through the companion keeps that mode. st is the pane's session, companion says whether a row has an id already; ok
// is false when there is none to make.
func AgyCompanion(st BackfillState, conversation, mode string, companion func(id string) bool) (id string, ok bool) {
	if conversation == "" || mode == "" || st.Launcher == "" || st.AppMode == "" {
		return "", false
	}
	id = AgyAgent + "-" + conversation
	return id, !companion(id)
}

// ResumeSession is the session whose resume command agent a's pane needs: the
// one bound to the pane, else the one herdr reports. ok is false for a pane of
// another host and for an agent that names no session that can be resumed.
func ResumeSession(a host.Agent, bound string) (id string, ok bool) {
	if a.PaneID == "" || host.ParsePane(a.PaneID).Kind != host.Herdr {
		return "", false
	}
	id = cmp.Or(bound, a.SessionID())
	placeholder := light.OtherSessionID(a.Agent, a.PaneID)
	switch a.Agent {
	case AgyAgent:
		return placeholder, true
	case "cursor":
		id = cmp.Or(id, placeholder)
		return id, cursor.EIsCursorSessionID(id) || id == placeholder
	}
	return id, ValidID(id)
}

// ResumeRow is what the node knows of one running agent as a backfill begins.
type ResumeRow struct {
	pane, id, agent   string
	cwd, conversation string
	tab, pendingTab   string // the tab mark herdr shows, and the one still to be told to it
	state             BackfillState
	known             bool
}

// NewResumeRow is agent a running session id (ResumeSession) in the native
// conversation; known is false when Persona has no record of the session.
func NewResumeRow(a host.Agent, id, conversation string, state BackfillState, known bool) ResumeRow {
	return ResumeRow{pane: a.PaneID, id: id, agent: a.Agent, cwd: cmp.Or(a.ForegroundCwd, a.Cwd), conversation: conversation,
		tab: a.Tokens[PersonaTabToken], state: state, known: known}
}

// WithTab adds the tab mark of herdr's layout, for an agent row without one,
// and the mark herdr could not be told yet.
func (r ResumeRow) WithTab(layout, pending string) ResumeRow {
	r.tab, r.pendingTab = cmp.Or(r.tab, layout), pending
	return r
}

// needsTab reports whether the pane Persona opened for the session lost its mark.
func (r ResumeRow) needsTab() bool {
	return r.known && r.state.PersonaTab && r.state.Pane == r.pane && r.tab != r.id && r.pendingTab != r.id
}

// launch is the row's record as far as the session's state says it.
func (r ResumeRow) launch() Launch {
	kind, st := cmp.Or(r.agent, string(agentexec.FamilyForName(r.state.Launcher)), "claude"), r.state
	return Launch{
		Agent: kind, Launcher: st.Launcher, Model: st.Model, Effort: st.ModelEffort,
		Mode:     BackfillMode(kind, st.AppMode, st.AppModeExplicit, st.DispatchReadonly, st.AppModeValid),
		PlanThen: BackfillPlanThen(kind, st.PlanThen, st.DispatchReadonly), DispatchReadonly: st.DispatchReadonly, Visitor: st.Visitor, SkipLiveReplies: st.SkipLiveReplies,
		ID: r.id, AgyConversation: r.conversation, TaskInstructions: CodexKeptTaskInstructions(st.TaskInstructionChannel, st.TaskInstructions),
		TaskInstructionFile: st.TaskInstructionFile, Cwd: st.Cwd, MCPPolicy: recordwire.CloneMCPPolicy(st.MCPPolicy),
	}
}

// Unreported is an agent whose command herdr does not have, or one that left
// its directory: the pane is claimed, the command is still to be made.
type Unreported struct {
	pane, paneCwd string
	spec          Launch
	state         BackfillState
}

// Pane is the agent's pane, and Cwd the directory it is in now.
func (u Unreported) Pane() string { return u.pane }
func (u Unreported) Cwd() string  { return u.paneCwd }

// State is the session's record as the claim read it.
func (u Unreported) State() BackfillState { return u.state }

// Launch is what the session's record says of its start. Only a Claude needs
// its settings resolved again (whole false); any other agent's is whole.
func (u Unreported) Launch() (spec Launch, whole bool) {
	return u.spec, !RestoreOf(u.spec.Agent).IsClaude()
}

// paneMark is a tab mark herdr lost, held the server a pane was reported to.
type paneMark struct{ pane, id string }
type heldReport struct{ pane, server string }

// BackfillPlan is what a backfill has to do, in the order it does it.
type BackfillPlan struct {
	held    []heldReport
	tabs    []paneMark
	moved   []string
	changed []string
	drifted []Unreported
	starts  []Unreported
}

// Claim plans the backfill of the rows and claims it: a pane without a record
// gets one now, so a later look does not take it again. The caller keeps pane
// bindings still from reading the rows until Claim returns.
func (b *LaunchBook) Claim(rows []ResumeRow) *BackfillPlan {
	p := &BackfillPlan{}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, r := range rows {
		spec, held := b.launches[r.pane]
		held = held && spec.ID == r.id
		if !held && (!r.known || r.state.Launcher == "") {
			continue // not started by Persona (the user's own agent)
		}
		if r.needsTab() {
			p.tabs = append(p.tabs, paneMark{r.pane, r.id})
		}
		if !held {
			spec = r.launch()
			b.holdLocked(r.pane, spec)
			p.starts = append(p.starts, Unreported{pane: r.pane, paneCwd: r.cwd, spec: spec, state: r.state})
			continue
		}
		if RestoreOf(spec.Agent).ByConversation() && spec.AgyConversation != r.conversation {
			spec.AgyConversation, spec.Server = r.conversation, ""
			b.launches[r.pane] = spec
			p.changed = append(p.changed, r.pane)
			continue
		}
		if RestoreOf(spec.Agent).IsClaude() && r.cwd != "" && spec.Cwd != "" && spec.ResumeCwd == "" &&
			filepath.Clean(r.cwd) != filepath.Clean(spec.Cwd) && r.cwd != spec.driftCheckedCwd {
			p.drifted = append(p.drifted, Unreported{pane: r.pane, paneCwd: r.cwd, spec: spec, state: r.state})
		}
		if spec.Server != "" {
			p.held = append(p.held, heldReport{r.pane, spec.Server})
		}
	}
	return p
}

// Recheck finds the panes whose herdr server is another one than took their
// command, and claims them: a look while the report is out sends no second one.
func (b *LaunchBook) Recheck(p *BackfillPlan, h ResumeReporter) {
	if len(p.held) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, r := range p.held {
		if s := h.ServerID(ctx, host.ParsePane(r.pane)); s != "" && s != r.server {
			p.moved = append(p.moved, r.pane)
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, pane := range p.moved {
		if cur, ok := b.launches[pane]; ok {
			cur.Server = ""
			b.launches[pane] = cur
		}
	}
}

// Empty reports a plan with nothing to do.
func (p *BackfillPlan) Empty() bool {
	return len(p.starts)+len(p.moved)+len(p.changed)+len(p.tabs)+len(p.drifted) == 0
}

// Tabs are the panes whose tab mark herdr lost, each with the session it marks.
func (p *BackfillPlan) Tabs() iter.Seq2[string, string] {
	return func(yield func(pane, id string) bool) {
		for _, m := range p.tabs {
			if !yield(m.pane, m.id) {
				return
			}
		}
	}
}

// Moved are the panes on a new herdr server, Changed those whose agent went on
// in another conversation: each is reported again from its record.
func (p *BackfillPlan) Moved() []string   { return p.moved }
func (p *BackfillPlan) Changed() []string { return p.changed }

// Drifted are the reported Claudes that left their directory, Starts the agents
// without a command.
func (p *BackfillPlan) Drifted() []Unreported { return p.drifted }
func (p *BackfillPlan) Starts() []Unreported  { return p.starts }

// CheckedDrift records where a drifted Claude's resume goes: the directory of
// its transcript and its profile, "" for what stays as it is. changed says the
// command has to be reported again; the look itself is not repeated for the
// same directory.
func (b *LaunchBook) CheckedDrift(u Unreported, configDir, resumeCwd string) (spec Launch, changed bool) {
	spec, _ = b.change(u.pane, u.spec.ID, func(l *Launch) {
		l.driftCheckedCwd = u.paneCwd
		if resumeCwd != "" && l.ResumeCwd != resumeCwd {
			l.ResumeCwd, changed = resumeCwd, true
		}
		if !l.Visitor && l.ConfigDir == "" && configDir != "" {
			l.ConfigDir, changed = configDir, true
		}
	})
	return spec, changed
}

// Resolved records the whole spec of a claimed start. ok is false when the pane
// moved on meanwhile (a start, a SessionStart).
func (b *LaunchBook) Resolved(u Unreported, spec Launch) (ok bool) {
	b.change(u.pane, u.spec.ID, func(l *Launch) {
		if ok = l.AgyConversation == u.spec.AgyConversation; ok {
			*l = spec
		}
	})
	return ok
}
