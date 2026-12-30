// The launch book of the Herdr cluster: how Persona started the agent in each
// herdr pane, whose resume report is out, and what each report settled. The
// node's entries drive a report or a backfill step by step; the book keeps the
// records, decides and talks to herdr.

package herdr

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// ResumeReporter is the classic herdr host surface a resume report needs.
type ResumeReporter interface {
	ServerID(ctx context.Context, pane host.PaneRef) string
	ServerVersion(ctx context.Context, pane host.PaneRef) string
	PaneReportResume(ctx context.Context, pane host.PaneRef, source, agentName, reportID string, argv []string) error
}

// LaunchBook owns the launch records of herdr panes with their lock, the turns
// of their reports and which herdr servers it has warned about. The zero value
// is ready. Its lock is innermost: nothing that locks is called while it is held.
type LaunchBook struct {
	mu       sync.Mutex
	launches map[string]Launch
	dropped  map[string]bool // herdr servers (ServerID) too old to keep a resume command, each warned about once
	turns    ResumeLocks
}

// Of is how the pane's agent was started.
func (b *LaunchBook) Of(pane string) (Launch, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	spec, ok := b.launches[pane]
	return spec, ok
}

// Hold records how the pane's agent was started.
func (b *LaunchBook) Hold(pane string, spec Launch) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.holdLocked(pane, spec)
}

func (b *LaunchBook) holdLocked(pane string, spec Launch) {
	if b.launches == nil {
		b.launches = map[string]Launch{}
	}
	b.launches[pane] = spec
}

// change edits the pane's record while it still is session id's, and returns it.
func (b *LaunchBook) change(pane, id string, edit func(*Launch)) (Launch, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	spec, ok := b.launches[pane]
	if !ok || spec.ID != id {
		return Launch{}, false
	}
	edit(&spec)
	b.launches[pane] = spec
	return spec, true
}

// Move gives the record of session from to session to, whose agent runs in the
// pane now. With again its command counts as never reported.
func (b *LaunchBook) Move(pane, from, to string, again bool) (Launch, bool) {
	return b.change(pane, from, func(l *Launch) {
		l.ID = to
		if again {
			l.Server = ""
		}
	})
}

// FollowMode keeps a Claude that Persona started in an explicit mode on the
// mode it runs in now. pick distinguishes the owner's pick (always honored)
// from a hook-reported mode (only when the launch already carried a mode).
func (b *LaunchBook) FollowMode(id, mode string, pick bool) (pane string, spec Launch, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for p, cur := range b.launches {
		if cur.ID != id || !RestoreOf(cur.Agent).IsClaude() {
			continue
		}
		if cur.Mode == mode || (cur.Mode == "" && !pick) {
			return "", Launch{}, false
		}
		cur.Mode = mode
		b.launches[p] = cur
		return p, cur, true
	}
	return "", Launch{}, false
}

// Redisplay gives every Claude's record the live replies plugin that plugin
// names for it now, and returns the records that changed, by pane.
func (b *LaunchBook) Redisplay(plugin func(hooks string, skip bool) string) map[string]Launch {
	b.mu.Lock()
	defer b.mu.Unlock()
	changed := map[string]Launch{}
	for pane, spec := range b.launches {
		if !RestoreOf(spec.Agent).IsClaude() {
			continue
		}
		if d := plugin(spec.Hooks, spec.SkipLiveReplies); d != spec.Display {
			spec.Display = d
			b.launches[pane] = spec
			changed[pane] = spec
		}
	}
	return changed
}

// Turn waits for the pane's report in flight, if any, and returns the end of
// this one: reports for one pane take turns, and each says the newest record.
func (b *LaunchBook) Turn(pane string) (done func()) { return b.turns.Lock(pane) }

// NoteConversation records the native conversation session id runs in the pane.
func (b *LaunchBook) NoteConversation(pane, id, conversation string) {
	b.change(pane, id, func(l *Launch) { l.AgyConversation = conversation })
}

// Report gives herdr argv, the resume command of the agent spec started in
// pane, and records the server that settled it: one that took it, or one too
// old to keep it. guard names the active launch hook's variable, "" for none.
// The caller holds the pane's Turn; ctx only supplies values, so a caller that
// gives up cannot leave the report half-done.
func (b *LaunchBook) Report(ctx context.Context, h ResumeReporter, pane string, spec Launch, argv []string, guard string, logf func(format string, args ...any)) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	agentName, reportID := spec.Agent, spec.ID
	if agentName == "" {
		agentName = "claude"
	}
	if spec.AgyConversation != "" {
		reportID = spec.AgyConversation
	}
	ref := host.ParsePane(pane)
	server := h.ServerID(ctx, ref) // before the report: a newer server replaces this one meanwhile
	if v := h.ServerVersion(ctx, ref); DropsResume(v) {
		if b.firstDrop(server) {
			logf("herdr resume: herdr %s drops resume commands (they need herdr %d.%d.%d or later): after a herdr restart the agents "+
				"Persona started in it resume bare (claude --resume <id>), off their launchers, until herdr is upgraded",
				v, ResumeArgvMinHerdr[0], ResumeArgvMinHerdr[1], ResumeArgvMinHerdr[2])
		}
		if guard != "" {
			logf("herdr resume: %s (%s): herdr %s drops resume_argv while %s is active; upgrade herdr to prevent bare restore",
				pane, spec.ID, v, guard)
		}
	} else if err := h.PaneReportResume(ctx, ref, ResumeSource, agentName, reportID, argv); err != nil {
		logf("herdr resume: %s (%s): %v", pane, spec.ID, err)
		return
	}
	b.change(pane, spec.ID, func(l *Launch) {
		if l.AgyConversation == spec.AgyConversation {
			l.Server = server
		}
	})
}

// firstDrop reports the first time a server is found to drop resume commands,
// which only an upgrade of herdr on this computer changes.
func (b *LaunchBook) firstDrop(server string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.dropped[server] {
		return false
	}
	if b.dropped == nil {
		b.dropped = map[string]bool{}
	}
	b.dropped[server] = true
	return true
}
