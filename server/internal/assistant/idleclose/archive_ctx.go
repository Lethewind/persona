package idleclose

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type archiveSourceCtxKey struct{}

// WithArchiveSource attaches a cloned archive source annotation to ctx when non-empty.
func WithArchiveSource(ctx context.Context, src *proto.ArchiveSource) context.Context {
	if src.Empty() {
		return ctx
	}
	return context.WithValue(ctx, archiveSourceCtxKey{}, src.Clone())
}

// ArchiveSourceFrom returns a clone of any archive source annotation carried by ctx.
func ArchiveSourceFrom(ctx context.Context) *proto.ArchiveSource {
	src, _ := ctx.Value(archiveSourceCtxKey{}).(*proto.ArchiveSource)
	return src.Clone()
}

// ClientPlatformFromRequest extracts and clips the client platform name from an HTTP request header.
func ClientPlatformFromRequest(r *http.Request, clip func(string, int) string) string {
	if r == nil {
		return ""
	}
	raw := strings.TrimSpace(r.Header.Get(assistantwire.ClientHeader))
	if raw == "" {
		return ""
	}
	if platform, _, ok := strings.Cut(raw, "/"); ok {
		raw = strings.TrimSpace(platform)
	}
	return clip(raw, 64)
}

// RequestArchiveSource constructs an ArchiveSource describing an HTTP archive request.
func RequestArchiveSource(r *http.Request, kind proto.ArchiveSourceKind, action proto.ArchiveSourceAction, clip func(string, int) string) *proto.ArchiveSource {
	var device string
	if r != nil {
		device = clip(strings.TrimSpace(r.Header.Get(assistantwire.DeviceNameHeader)), 128)
	}
	return &proto.ArchiveSource{
		Kind:   kind,
		Action: action,
		Client: ClientPlatformFromRequest(r, clip),
		Device: device,
	}
}

// ApplyConfirmationFence computes the updated archive record for a force-archive provisional fence or rollback.
// It returns (next, changedAt, write), where write is false when a rollback sees a newer archive generation.
func ApplyConfirmationFence(prev archiveread.Record, hasPrev bool, snapshot proto.Session, rowChangedAt *time.Time, closing bool, now time.Time, fenceTTL time.Duration, src *proto.ArchiveSource) (archiveread.Record, time.Time, bool) {
	if closing {
		changedAt := archiveread.NextChangedAt(prev.ChangedAt, now)
		rec := archiveread.Record{
			Session:   snapshot,
			Archived:  true,
			ChangedAt: changedAt,
			ClosedAt:  now.Add(fenceTTL),
			Source:    src,
		}
		return rec, changedAt, true
	}
	if !hasPrev || rowChangedAt == nil || !prev.ChangedAt.Equal(*rowChangedAt) {
		return prev, prev.ChangedAt, false
	}
	prev.Archived = false
	prev.ClosedAt = time.Time{}
	prev.Source = nil
	prev.ChangedAt = archiveread.NextChangedAt(prev.ChangedAt, now)
	return prev, prev.ChangedAt, true
}

// SortArchivedSessions sorts archived session rows newest-first with deterministic machine/session tie-breaking.
func SortArchivedSessions(out []proto.Session, keyOf func(machine, session string) string) {
	slices.SortFunc(out, func(a, b proto.Session) int {
		if a.UpdatedAt.After(b.UpdatedAt) {
			return -1
		}
		if b.UpdatedAt.After(a.UpdatedAt) {
			return 1
		}
		return cmp.Compare(keyOf(a.MachineID, a.SessionID), keyOf(b.MachineID, b.SessionID))
	})
}

// ArchiveWriteVetoed reports whether a failed archive persistence was vetoed by an archive generation change or
// owner-activity cancellation before persistence committed (distinct from transient storage errors or timeouts).
func ArchiveWriteVetoed(aerr, parentErr, watchErr error, changedAt time.Time) bool {
	if aerr == nil || !changedAt.IsZero() {
		return false
	}
	if errors.Is(aerr, ErrArchiveGenerationChanged) {
		return true
	}
	return parentErr == nil && watchErr != nil && !errors.Is(watchErr, context.DeadlineExceeded)
}

// RefusalActive reports whether a previous retirement refusal for row is still within its retry backoff window.
func RefusalActive(refusedUpdated, rowUpdated, refusedAt, now time.Time, retry time.Duration) bool {
	return refusedUpdated.Equal(rowUpdated) && now.Sub(refusedAt) < retry
}

// ShouldQueueNativeArchive reports whether a persisted archive state transition should trigger native provider archival.
func ShouldQueueNativeArchive(next, prev archiveread.Record, archived, nativeAsked bool) bool {
	switch {
	case next.PersonaOnly():
		return false
	case !archived && prev.ReadOnlyCodex:
		return false
	case !archived && prev.PersonaOnly() && !nativeAsked:
		return false
	default:
		return true
	}
}

// BuildArchiveRecord builds the next durable archive record and its monotonic ChangedAt timestamp.
func BuildArchiveRecord(prev archiveread.Record, snapshot, original proto.Session, archived bool, now time.Time, src *proto.ArchiveSource) (archiveread.Record, time.Time) {
	changedAt := archiveread.NextChangedAt(prev.ChangedAt, now)
	return archiveread.Record{
		Session:       snapshot,
		Archived:      archived,
		ReadOnlyCodex: archived && archiveread.ReadOnlyCodexWait(original),
		ChangedAt:     changedAt,
		Source:        src,
	}, changedAt
}

// NormalizeLoadedArchiveTitles clips legacy full-prompt titles on loaded archive records.
func NormalizeLoadedArchiveTitles(records map[string]archiveread.Record) {
	for key, rec := range records {
		if title := transcript.ListTitle(rec.Session.Title); title != rec.Session.Title {
			rec.Session.Title = title
			records[key] = rec
		}
	}
}

// StampArchiveWrites stamps write sequence n onto every record that changed compared to prev.
func StampArchiveWrites(prev, next map[string]archiveread.Record, n uint64) {
	for key, rec := range next {
		if old, ok := prev[key]; !ok || old.Archived != rec.Archived ||
			!old.ChangedAt.Equal(rec.ChangedAt) || !old.ClosedAt.Equal(rec.ClosedAt) ||
			!old.Source.Equal(rec.Source) {
			rec.StampWrite(n)
			next[key] = rec
		}
	}
}

// CancelCapturedConfirmations resolves only the originally captured confirmation interaction IDs after force close.
func CancelCapturedConfirmations(pending []proto.Interaction, machineID, sid string, ixIDs []string, resolve func(string, proto.Resolution) error, onErr func(string, error)) {
	captured := CapturedIDSet(ixIDs)
	for _, ix := range pending {
		if ix.MachineID != machineID || ix.SessionID != sid || !captured[ix.ID] {
			continue
		}
		r, ok := CancelResolution(ix.Kind)
		if !ok {
			r = proto.Resolution{Dismiss: true}
		}
		if err := resolve(ix.ID, r); err != nil {
			onErr(ix.ID, err)
		}
	}
}

// InterruptConfirmed requires evidence from the original terminal when an
// interrupt was not acknowledged. Idle history cannot speak for a live pane.
func InterruptConfirmed(target, current proto.Session) bool {
	if target.Agent == "codex" {
		if current.Agent != target.Agent || current.Rev < target.Rev || current.SourceKind == "codex_history" || current.PaneID != target.PaneID {
			return false
		}
		if target.PaneID == "" {
			if current.SourceKind != target.SourceKind || current.SourceInstanceID != target.SourceInstanceID {
				return false
			}
		} else {
			if current.SourceKind != "" && (current.Capabilities == nil || !current.Capabilities.Terminal) {
				return false
			}
			// A terminal waiting on a prompt can briefly read idle or offline
			// while the same turn and screen are still present.
			if (target.Status == proto.StatusBlocked || target.Status == proto.StatusUnknown) && current.Status != proto.StatusInterrupted && current.Rev <= target.Rev {
				return false
			}
		}
	}
	switch current.Status {
	case proto.StatusIdle, proto.StatusDone, proto.StatusOffline, proto.StatusInterrupted:
		return true
	}
	return false
}

// CancelPendingConfirmations rejects requests before interrupting a turn. Dismissing
// a screen only hands it back to the computer. It sends no key and cannot settle
// the interrupt. Leave that card until the terminal actually moves on.
func CancelPendingConfirmations(pending []proto.Interaction, sameMachine func(string) bool, sid string, resolve func(string, proto.Resolution) error, onErr func(string, error)) bool {
	rejected := false
	for _, ix := range pending {
		if !sameMachine(ix.MachineID) || ix.SessionID != sid || ix.Kind == proto.IxScreen {
			continue
		}
		r, ok := CancelResolution(ix.Kind)
		if !ok {
			continue
		}
		if err := resolve(ix.ID, r); err == nil {
			rejected = true
		} else {
			onErr(ix.ID, err)
		}
	}
	return rejected
}

// NonChainCloseInteraction builds the irreversible permission interaction for a non-custody close/force-close request.
func NonChainCloseInteraction(id, callerMachine, callerSession, toolName, summary string, args []byte, cwd string, now time.Time) proto.Interaction {
	return proto.Interaction{
		ID: id, MachineID: callerMachine, SessionID: callerSession, Kind: proto.IxPermission,
		ToolName: toolName, Summary: summary, ToolInput: args, SessionTitle: "Persona",
		DecisionClass: proto.DecisionIrreversible, Cwd: cwd, CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute),
	}
}
