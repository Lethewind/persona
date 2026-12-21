package assistant

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// "Archive and close" (docs/protocol/protocol.md "Agent session archives"): the session is archived, then its agent is
// closed on its computer the way a finished task's agent is (session.retire, node retire.go, tasks_close.go): its tab
// and process go, its transcript and how it was started stay, and the next message to it resumes it (claude --resume,
// codex resume). Restoring it from Archived reopens nothing.
//
// A busy agent is refused before anything changes (409 agent_busy): working, waiting for an answer, background work,
// running subagents or workflows (agentArchiveBusy), and also a /loop, queued messages or a server it runs (closing
// would stop what the user may be using). The archive comes first and is never undone by the close: when the node
// refuses (it cannot bring the agent back: another tool owns it, its engine continues sessions itself, its launcher is
// unknown…), the computer is offline, or the call fails, the session stays archived and still open, and the answer
// says so with the reason. The user can close it from the computer or restore it.

// Outcomes of the close in an "Archive and close" answer (stable: clients branch on them).
const (
	archiveCloseClosed     = "closed"      // its tab and process are gone
	archiveCloseNotRunning = "not_running" // it was not running: nothing to close
	archiveCloseRefused    = "refused"     // the node would not close it (reason, detail)
	archiveCloseOffline    = "offline"     // its computer is not connected
	archiveCloseFailed     = "failed"      // the call failed (detail)
)

// agentArchiveCloseTimeout bounds the node's close (it interrupts the agent, waits and closes the tab).
var agentArchiveCloseTimeout = 20 * time.Second

// agentArchiveCloseResult is what "Archive and close" did beyond the archive: the outcome, an i18n key saying why it
// is still open (empty when closed or not running), and the node's own words when it gave any.
type agentArchiveCloseResult struct {
	Closed    bool
	Outcome   string
	ReasonKey string
	Detail    string
	// Session is the id the archive is kept under (archiveread.SessionIDOf): a pane's row's conversation's own id.
	Session string
}

// archiveAndCloseAgentSession archives machine mid's session sid and closes its agent on its computer. The error is a
// refusal (nothing changed: unknown, assistant, busy) or a storage failure (nothing changed either); with no error the
// session is archived and the result says whether its agent was closed.
func (svc *Service) archiveAndCloseAgentSession(ctx context.Context, mid, sid string) (agentArchiveCloseResult, error) {
	look, cancel := context.WithTimeout(ctx, agentArchiveTimeout)
	row, err := svc.agentArchiveTarget(look, mid, sid)
	cancel()
	if err != nil {
		return agentArchiveCloseResult{}, err
	}
	if archiveread.CloseBusy(row) {
		return agentArchiveCloseResult{}, archiveBusyRefusal(row, true)
	}
	if row, err = svc.setAgentArchive(ctx, row.MachineID, row.SessionID, true); err != nil {
		return agentArchiveCloseResult{}, err
	}
	res := svc.retireArchived(ctx, row)
	res.Session = archiveread.SessionIDOf(row)
	if res.Closed {
		// What the agent wrote while it was closed must not bring the session back (agentArchive.activeAfter).
		if _, err := svc.noteAgentArchiveClosed(ctx, row, time.Now().UTC(), true); err != nil {
			svc.logf("agent archive %s/%s: note close: %v", row.MachineID, row.SessionID, err)
			// The terminal is gone even when its secondary metadata could not be saved. Recheck the generation before
			// preserving the immediate retry, so a newer restore cannot be overwritten after a read/lock failure too.
			svc.retryNativeArchiveClosed(ctx, row)
		}
	}
	return res, nil
}

// retireActivityGuard carries the session activity version and pane observed before a guarded idle close so the node
// rejects concurrent activity version or pane changes before closing the terminal.
type retireActivityGuard struct {
	Enabled   bool
	Rev       int64
	HasRev    bool
	UpdatedAt time.Time
	Pane      string
}

type sessionRetireParams struct {
	Session           wireids.SessionID `json:"session_id"`
	CloseTerminal     bool              `json:"close_terminal,omitempty"`
	AfterExit         bool              `json:"after_exit,omitempty"`
	ExpectedRev       int64             `json:"expected_rev,omitempty"`
	HasExpectedRev    bool              `json:"has_expected_rev,omitempty"`
	ExpectedUpdatedAt time.Time         `json:"expected_updated_at,omitzero"`
	ExpectedPane      string            `json:"expected_pane_id,omitempty"`
}

// retireArchived closes the archived session's agent through its node. A runtime with a declared close capability
// uses session.close; a terminal agent uses session.retire; guarded idle closes use session.retire_guarded and fail
// closed on older nodes or unconfirmed responses without degrading to unguarded close.
func (svc *Service) retireArchived(ctx context.Context, row proto.Session, guards ...retireActivityGuard) agentArchiveCloseResult {
	if row.Status == proto.StatusOffline {
		return agentArchiveCloseResult{Outcome: archiveCloseNotRunning}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentArchiveCloseTimeout)
	defer cancel()
	var out struct {
		Closed        bool `json:"closed"`
		GuardVerified bool `json:"guard_verified"`
	}
	guarded := len(guards) > 0 && guards[0].Enabled
	runtimeClose := row.Capabilities != nil && row.Capabilities.Close != nil && *row.Capabilities.Close
	if guarded && runtimeClose {
		return agentArchiveCloseResult{
			Outcome:   archiveCloseRefused,
			ReasonKey: "hub-agent_archives.close_engine",
			Detail:    "guarded idle close is not supported for runtime close",
		}
	}
	method := deviceSessionRetire
	if guarded {
		method = deviceSessionRetireGuarded
	} else if runtimeClose {
		method = "session.close"
	}
	// close_terminal: the user asked to close it (a node before #4754 closes it anyway).
	// For an explicit Archive and close (unguarded, terminal-backed), also pass after_exit so a pane whose Agent
	// exited between list and retire is still reclaimed instead of left stranded at its shell.
	params := sessionRetireParams{
		Session:       wireids.SessionID(row.SessionID),
		CloseTerminal: !runtimeClose,
		AfterExit:     !guarded && !runtimeClose,
	}
	if guarded {
		g := guards[0]
		params.ExpectedRev = g.Rev
		params.HasExpectedRev = g.HasRev
		params.ExpectedUpdatedAt = g.UpdatedAt
		params.ExpectedPane = g.Pane
	}
	err := svc.call(ctx, row.MachineID, method, params, &out)
	var re *rpc.Error
	switch {
	case err == nil && guarded && !out.GuardVerified:
		return agentArchiveCloseResult{
			Outcome:   archiveCloseRefused,
			ReasonKey: "hub-agent_archives.close_node_old",
			Detail:    "node did not confirm guarded retire verification",
		}
	case err == nil && (runtimeClose || out.Closed):
		svc.logf("agent archive %s/%s: closed its agent", row.MachineID, row.SessionID)
		return agentArchiveCloseResult{Closed: true, Outcome: archiveCloseClosed}
	case err == nil:
		return agentArchiveCloseResult{Outcome: archiveCloseNotRunning}
	case errors.As(err, &re) && re.Code == "not_retirable":
		why := strings.TrimSpace(re.Message)
		return agentArchiveCloseResult{Outcome: archiveCloseRefused, ReasonKey: archiveread.RetireRefusalKey(why), Detail: why}
	case errors.Is(err, ErrNoDevice) || apierr.NodeCode(err) == "node_unreachable":
		return agentArchiveCloseResult{Outcome: archiveCloseOffline, ReasonKey: "hub-agent_archives.close_offline"}
	case archiveread.IsUnknownNodeMethod(err, method):
		detail := err.Error()
		if errors.As(err, &re) && strings.TrimSpace(re.Message) != "" {
			detail = re.Message
		}
		// a node from before session.retire or session.retire_guarded ("unknown method"): refuse fail-closed
		return agentArchiveCloseResult{Outcome: archiveCloseRefused, ReasonKey: "hub-agent_archives.close_node_old", Detail: detail}
	default:
		svc.logf("agent archive %s/%s: close: %v", row.MachineID, row.SessionID, err)
		return agentArchiveCloseResult{Outcome: archiveCloseFailed, ReasonKey: "hub-agent_archives.close_failed", Detail: err.Error()}
	}
}

// noteAgentArchiveClosed marks the generation that started a close closed at `at`. It returns the archive read marker
// for the completion's publish, or zero when a restore/re-archive won and there is nothing to publish. When
// retryNative is set, the native retry is emitted under the archive gate only after this generation's close metadata
// is saved.
func (svc *Service) noteAgentArchiveClosed(ctx context.Context, s proto.Session, at time.Time, retryNative bool) (uint64, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentArchiveTimeout)
	defer cancel()
	b := &svc.agentArchives
	if err := b.lock(ctx); err != nil {
		return 0, err
	}
	if err := svc.loadAgentArchivesLocked(ctx); err != nil {
		b.unlock()
		return 0, err
	}
	sid := archiveread.SessionIDOf(s) // where noteAgentArchiveAt kept it
	key := runtimeListID(s.MachineID, sid)
	rec, ok := b.records[key]
	if !ok || !rec.Archived || s.ArchiveChangedAt == nil || !rec.ChangedAt.Equal(*s.ArchiveChangedAt) {
		b.unlock()
		return 0, nil
	}
	if err := b.snapshot.Close(ctx, svc.archiveStore(), agentArchivesKey, b.records, key, at, &b.writes); err != nil {
		b.unlock()
		return 0, err
	}
	if retryNative && !rec.PersonaOnly() && !idleclose.RequiresRetirementToken(rec.Session, rec.Source) { // an automatic archive leaves the tool alone (#25036)
		svc.nativeArchiveWanted(proto.Session{MachineID: s.MachineID, SessionID: sid}, true) // its terminal is gone: the tool's archive goes through now
	}
	writes := b.writes.Load()
	b.unlock()
	markArchivedSessionRead(svc, ctx, s)
	return writes, nil
}

// retryNativeArchiveClosed preserves the immediate retry after a close metadata error only if the close's generation
// is still current. In particular, a read failure after a newer restore must not put back the old native archive wish.
func (svc *Service) retryNativeArchiveClosed(ctx context.Context, s proto.Session) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentArchiveTimeout)
	defer cancel()
	b := &svc.agentArchives
	if err := b.lock(ctx); err != nil {
		return
	}
	defer b.unlock()
	if err := svc.loadAgentArchivesLocked(ctx); err != nil {
		return
	}
	sid := archiveread.SessionIDOf(s)
	rec, ok := b.records[runtimeListID(s.MachineID, sid)]
	if !ok || !rec.Archived || s.ArchiveChangedAt == nil || !rec.ChangedAt.Equal(*s.ArchiveChangedAt) || rec.PersonaOnly() || idleclose.RequiresRetirementToken(rec.Session, rec.Source) {
		return
	}
	svc.nativeArchiveWanted(proto.Session{MachineID: s.MachineID, SessionID: sid}, true)
}

// archiveAndCloseHTTP is POST /api/v1/sessions/{mid}/{sid}/archive?close=1: 200 once archived, with what the close
// did; refusals and storage failures are answered as a plain archive answers them.
func (svc *Service) archiveAndCloseHTTP(w http.ResponseWriter, r *http.Request, mid string) {
	ctx := withArchiveSource(r.Context(), requestArchiveSource(r, proto.ArchiveSourceUser, proto.ArchiveActionArchiveClose))
	res, err := svc.archiveAndCloseAgentSession(ctx, mid, r.PathValue("sid"))
	if err != nil {
		svc.writeAgentArchiveError(w, err)
		return
	}
	closeBody := map[string]any{"closed": res.Closed, "outcome": res.Outcome}
	if res.ReasonKey != "" {
		closeBody["reason"] = i18n.T(i18n.OfWriter(w), res.ReasonKey)
	}
	if res.Detail != "" {
		closeBody["detail"] = res.Detail
	}
	if m, ok := svc.fleetMachine(mid); ok {
		mid = m.ID
	}
	apierr.WriteJSON(w, map[string]any{"ok": true, "archived": true, "close": closeBody,
		"native": svc.nativeArchiveAwaited(r.Context(), mid, cmp.Or(res.Session, r.PathValue("sid")))})
}
