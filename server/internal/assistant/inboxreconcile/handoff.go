package inboxreconcile

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// UnavailableChats is separate from sendable destinations and only included
// in the owner's opt-in detail response.
type UnavailableChats []unavailableChat

type unavailableChat struct {
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	Reason    string `json:"reason"`
}

// HandoffView evaluates destinations for one manager and one request.
type HandoffView struct {
	devs         ports.Devices
	archived     map[string]string
	archiveKnown bool
	guestOf      func(context.Context, string, string) ([]string, bool, error)
	excluded     func(string) func(*proto.Session) bool
}

func NewHandoffView(devs ports.Devices, archivedSet func() (map[string]string, bool),
	guestOf func(context.Context, string, string) ([]string, bool, error),
	excluded func(string) func(*proto.Session) bool) HandoffView {
	archived, known := archivedSet()
	return HandoffView{devs, archived, known, guestOf, excluded}
}

// HandoffTargetSink is the narrow write side of a hand-off target result.
// Targets only ever marks resumable conversations and records one computer's
// surviving sessions, so it depends on this port rather than on the concrete
// inbox-offer adapter that ranks and renders the result. The assistant
// composition root supplies that adapter (or a test double).
type HandoffTargetSink interface {
	// AllowResumableConversations includes offline conversations already checked for wake-on-send.
	AllowResumableConversations()
	// Computer adds one online computer with the sessions that survive filtering.
	Computer(name string, online bool, sessions []proto.Session)
}

// Targets keeps the legacy lists for clients that do not opt into wake-on-send.
// It writes the eligible computers into sink and returns the unavailable
// conversations for the owner's opt-in detail response.
func (v HandoffView) Targets(ctx context.Context, sink HandoffTargetSink, exclude *assistantwire.SessionRef, picker bool,
	sameMachine func(string, string) bool, hidden func(string, proto.Session) bool,
	isGuest func(context.Context, string, string) bool, rows func(string) []proto.Session) UnavailableChats {
	var unavailable UnavailableChats
	if v.devs == nil {
		return nil
	}
	if picker {
		sink.AllowResumableConversations()
	}
	for _, d := range v.devs.List() {
		if !d.Online {
			continue
		}
		excluded := v.excluded(d.ID)
		sessions := slices.DeleteFunc(rows(d.ID), func(row proto.Session) bool {
			if !row.Assistant {
				return picker && (!inboxReadable(row) || hidden(d.ID, row) || inboxStopped(row) || row.ReadOnlyReason != "")
			}
			processing := exclude != nil && exclude.SessionID == row.SessionID && sameMachine(exclude.MachineID, d.ID)
			if !d.Reachable || !v.archiveKnown || processing || excluded(&row) {
				return true
			}
			_, filed := v.archived[row.SessionID]
			if !picker {
				return filed || isGuest(ctx, d.ID, row.SessionID)
			}
			send, reason := v.status(ctx, row, filed)
			if reason != "" {
				unavailable = append(unavailable, unavailableChat{d.ID, row.SessionID, strings.TrimSpace(row.Title), reason})
			}
			return !send
		})
		sink.Computer(cmp.Or(d.Name, d.ID), d.Online, sessions)
	}
	return unavailable
}

// Destination rechecks the selected conversation at delivery. session.get
// only copies unified state, so read the manager's current marks as well.
func (v HandoffView) Destination(ctx context.Context, to assistantwire.SessionRef, row proto.Session,
	decorated func(string, string) (proto.Session, bool), isAssistant func(proto.Session) bool) (proto.Session, error) {
	missing := i18n.Err("http-status.not_found")
	if v.devs != nil {
		d, found := v.devs.Summary(to.MachineID)
		if !found || !d.Online || !d.Reachable {
			return proto.Session{}, missing
		}
		row, found = decorated(d.ID, to.SessionID)
		if !found {
			return proto.Session{}, missing
		}
	} else {
		row.Assistant = isAssistant(row)
	}
	if !row.Assistant || !v.archiveKnown || v.excluded(to.MachineID)(&row) {
		return proto.Session{}, missing
	}
	_, filed := v.archived[to.SessionID]
	send, reason := v.status(ctx, row, filed)
	if send {
		return row, nil
	}
	switch reason {
	case "archived":
		return proto.Session{}, i18n.Err("assistant-inbox_handoff.archived")
	case "stopped":
		return proto.Session{}, i18n.Err("assistant-inbox_handoff.stopped")
	case "read_only":
		return proto.Session{}, i18n.Err("assistant-inbox_handoff.read_only")
	default:
		return proto.Session{}, missing
	}
}

// The normal fleet view may clear a legacy terminal's read-only flags or suppress an
// offline turn error. Check the node's own row too, without changing that view.
func (v HandoffView) status(ctx context.Context, row proto.Session, filed bool) (send bool, reason string) {
	if !row.Assistant || !inboxReadable(row) || sessionauth.IsMeetingRoomCwd(row.Cwd) {
		return false, ""
	}
	switch row.Origin {
	case conversationhistory.OriginAside, sessionauth.OriginMeeting, "subagent", "weekly_review", conversationhistory.OriginInbox:
		return false, ""
	}
	if _, guest, err := v.guestOf(ctx, row.MachineID, row.SessionID); err != nil || guest {
		return false, ""
	}
	raw := row
	if v.devs != nil {
		var listed bool
		raw, listed = v.devs.Session(row.MachineID, row.SessionID)
		if !listed || !inboxReadable(raw) {
			return false, ""
		}
	}
	if filed || row.Archived || raw.Archived {
		return false, "archived"
	}
	if inboxStopped(row) || inboxStopped(raw) {
		return false, "stopped"
	}
	if row.ReadOnlyReason != "" || raw.ReadOnlyReason != "" || !relaypriority.A2ACanSendCapability(row) || !relaypriority.A2ACanSendCapability(raw) {
		return false, "read_only"
	}
	// A restart left a resumable conversation. The wake-only path is
	// for an ordinary offline terminal and requires status=offline.
	if row.Status == proto.StatusOffline || (row.State == proto.StateOffline && row.Status != proto.StatusInterrupted) {
		return row.Cwd != "" && row.PaneID == "" && relaypriority.A2AAssistantWakeAllowed(row, true), ""
	}
	return true, ""
}

// Nodes predating capabilities list ordinary sessions without a source kind.
// A send capability alone never grants permission to reveal a title.
func inboxReadable(row proto.Session) bool {
	if row.SessionID == "" || row.LogicalPlaceholder || row.IsAgentIntroduced() || row.IsSubagent || row.IsDeleted() || row.HiddenByDirectory() {
		return false
	}
	if row.Capabilities == nil {
		return row.SourceKind == ""
	}
	return row.Capabilities.Read
}

func inboxStopped(row proto.Session) bool {
	// The legacy node sends a fixed read_only_reason for stopped terminals (node/stopped.go).
	return row.TurnErrorKind == proto.TurnErrorStopped || relaypriority.A2AStopped(row) ||
		row.ReadOnlyReason == "stopped" || row.ReadOnlyReason == proto.CodeAgentStopped ||
		strings.HasPrefix(row.ReadOnlyReason, "Agent 已停止：") // i18n-ignore
}
