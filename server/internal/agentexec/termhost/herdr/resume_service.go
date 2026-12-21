// Resume report orchestration for the Herdr cluster. These are the execution-
// domain halves of the node's reportResume / holdResume / session-start move
// paths. The Node supplies the shared launch map + its mutex, the per-pane
// lock set, session-state writes, host resolution and the launch-exec hook
// seam through ResumeDeps; this package never imports internal/node.
//
// Faithful move; ordering, timeouts and the once-per-server warning are
// unchanged.

package herdr

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// ResumeReporter is the classic herdr host surface a resume report needs. The
// node's *herdrHost satisfies it through the moved classic.Host methods.
type ResumeReporter interface {
	ServerID(ctx context.Context, pane host.PaneRef) string
	ServerVersion(ctx context.Context, pane host.PaneRef) string
	PaneReportResume(ctx context.Context, pane host.PaneRef, source, agentName, reportID string, argv []string) error
}

// ResumeDeps extends BuildDeps with the node state and host seams the report
// orchestration needs.
type ResumeDeps interface {
	BuildDeps

	// Shared node mutex and launch map (the same n.mu / n.launches the node uses).
	LockNode()
	UnlockNode()
	Launches() map[string]Launch
	// EnsureLaunches initializes the launch map if the node has not yet. Called
	// with LockNode held.
	EnsureLaunches()
	ResumeLock(pane string) func()

	AgyConversation(id, pane string) string
	NoteAgyConversationMode(id, conversation, mode string)
	EnsureAgyHooksForLaunch()

	HookConfigured() bool
	HookEnvVar() string
	RefuseBareResumeArgv() []string
	IsManagedLauncher(name string) bool

	WaitAdd(delta int)
	WaitDone()

	// HerdrPaneReporter resolves the classic herdr host for a pane and confirms
	// it is the default classic server with a live client and a herdr pane.
	HerdrPaneReporter(pane string) (ResumeReporter, bool)
	// UpdatePersonaTabMove forwards a session move to the node's tab marker.
	UpdatePersonaTabMove(ctx context.Context, h ResumeReporter, pane, prevID, newID string)

	// Dropped-server warning dedupe (n.droppedResume under n.mu).
	DroppedResumeSeen(server string) bool
	MarkDroppedResume(server string)
}

// GoesThroughLaunchHook reports whether restoring spec via herdr passes through
// `personad launch` or `personad codex-start` (the entry points enforcing the
// launch-exec hook).
func GoesThroughLaunchHook(d ResumeDeps, spec Launch) bool {
	if spec.Agent == "codex" || spec.Managed {
		return true
	}
	if spec.Launcher != "" {
		return d.IsManagedLauncher(spec.Launcher)
	}
	return false
}

// WarnDroppedResume says once per herdr server (its ServerID) that it drops
// resume commands, which only an upgrade of herdr on this computer changes.
func WarnDroppedResume(d ResumeDeps, server, version string) {
	d.LockNode()
	seen := d.DroppedResumeSeen(server)
	d.MarkDroppedResume(server)
	d.UnlockNode()
	if !seen {
		d.Logf("herdr resume: herdr %s drops resume commands (they need herdr %d.%d.%d or later): after a herdr restart the agents "+
			"Persona started in it resume bare (claude --resume <id>), off their launchers, until herdr is upgraded",
			version, ResumeArgvMinHerdr[0], ResumeArgvMinHerdr[1], ResumeArgvMinHerdr[2])
	}
}

// ReportResume gives herdr the resume command of the agent Persona started in
// pane. Reports for one pane take turns; each reads the newest launch record
// when its turn comes. The caller ctx only supplies values; cancellation is
// detached so a giving-up hub cannot leave the report half-done.
func ReportResume(d ResumeDeps, ctx context.Context, h ResumeReporter, pane string, spec Launch) {
	unlock := d.ResumeLock(pane)
	defer unlock()

	d.LockNode()
	if cur, ok := d.Launches()[pane]; ok {
		spec = cur
	}
	d.UnlockNode()

	reportID := spec.ID
	if spec.Agent == "agy" {
		spec.AgyConversation = d.AgyConversation(spec.ID, pane)
		if spec.AgyConversation != "" {
			reportID = spec.AgyConversation
		}
		d.LockNode()
		if cur, ok := d.Launches()[pane]; ok && cur.ID == spec.ID {
			cur.AgyConversation = spec.AgyConversation
			d.Launches()[pane] = cur
		}
		d.UnlockNode()
		if spec.AgyConversation != "" {
			d.NoteAgyConversationMode(spec.ID, spec.AgyConversation, spec.Mode)
		}
	}

	hookActive := d.HookConfigured()
	argv, ok := AgentResumeArgv(d, spec, spec.ID)
	if hookActive && !ok && GoesThroughLaunchHook(d, spec) {
		d.Logf("herdr resume: %s (%s) reporting fail-closed refusal while %s is active", pane, spec.ID, d.HookEnvVar())
		argv, ok = d.RefuseBareResumeArgv(), true
	}
	if !ok {
		if spec.Agent == "omp" && d.OmpKnownFile(spec.ID) == "" {
			d.Logf("herdr resume: %s (%s) is an omp with no known session file: no resume command reported", pane, spec.ID)
		} else {
			d.Logf("herdr resume: %s (%s) not given a resume command (herdr would refuse it: an apostrophe, a control character or too long; or PowerShell 7 / its restore script is unavailable)", pane, spec.ID)
		}
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	agentName := spec.Agent
	if agentName == "" {
		agentName = "claude"
	}
	paneRef := host.ParsePane(pane)
	server := h.ServerID(ctx, paneRef) // before the report: a newer server replaces this one meanwhile
	settled := func() {
		d.LockNode()
		if cur, ok := d.Launches()[pane]; ok && cur.ID == spec.ID && cur.AgyConversation == spec.AgyConversation {
			cur.Server = server
			d.Launches()[pane] = cur
		}
		d.UnlockNode()
	}
	if v := h.ServerVersion(ctx, paneRef); DropsResume(v) {
		WarnDroppedResume(d, server, v)
		if hookActive {
			d.Logf("herdr resume: %s (%s): herdr %s drops resume_argv while %s is active; upgrade herdr to prevent bare restore",
				pane, spec.ID, v, d.HookEnvVar())
		}
		settled()
		return
	}
	if err := h.PaneReportResume(ctx, paneRef, ResumeSource, agentName, reportID, argv); err != nil {
		d.Logf("herdr resume: %s (%s): %v", pane, spec.ID, err)
		return
	}
	settled()
}

// HoldResume stores how the pane's agent was started and reports its resume
// command. The host is already resolved and confirmed as the classic herdr
// host with a client.
func HoldResume(d ResumeDeps, ctx context.Context, h ResumeReporter, pane, id string, spec Launch) {
	spec.ID = id
	var agyConv string
	if spec.Agent == "agy" {
		d.EnsureAgyHooksForLaunch()
		agyConv = d.AgyConversation(id, pane)
	}
	d.LockNode()
	if spec.Agent == "agy" {
		spec.AgyConversation = agyConv
	}
	d.EnsureLaunches()
	d.Launches()[pane] = spec
	d.UnlockNode()
	ReportResume(d, ctx, h, pane, spec)
}

// ResumeOnSessionStart follows a Persona-started agent to its new session id.
func ResumeOnSessionStart(d ResumeDeps, pane, id string, validID func(string) bool) {
	if pane == "" || !validID(id) {
		return
	}
	d.LockNode()
	spec, ok := d.Launches()[pane]
	prevID := spec.ID
	moved := ok && spec.ID != id
	if moved {
		spec.ID = id
		d.Launches()[pane] = spec
	}
	d.UnlockNode()
	if !moved {
		return
	}
	h, ok := d.HerdrPaneReporter(pane)
	if !ok {
		return
	}
	d.WaitAdd(1)
	go func() {
		defer d.WaitDone()
		ReportResume(d, context.Background(), h, pane, spec)
		d.UpdatePersonaTabMove(context.Background(), h, pane, prevID, id)
	}()
}

// ReportCursorResumeMove updates the resume command after a Cursor pane links
// to its native conversation or moves to another one.
func ReportCursorResumeMove(d ResumeDeps, pane, prevID, id string, spec Launch, isCursorID func(string) bool) {
	if pane == "" || !isCursorID(id) {
		return
	}
	h, ok := d.HerdrPaneReporter(pane)
	if !ok {
		return
	}
	d.WaitAdd(1)
	go func() {
		defer d.WaitDone()
		ReportResume(d, context.Background(), h, pane, spec)
		d.UpdatePersonaTabMove(context.Background(), h, pane, prevID, id)
	}()
}
