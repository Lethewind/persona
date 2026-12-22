package meetingroom

import (
	"context"
)

// AttendeeFacts is the projected session/room facts the verdict rule reads.
// It mirrors attendeeFacts without the Core proto types.
type attendeeFacts struct {
	Ours             bool
	Online           bool
	Found            bool
	Guest            bool
	Unknown          bool
	Settling         bool
	Running          bool
	BusyStatus       bool
	Starting         bool
	Background       bool
	NeedsYou         bool
	Subagent         bool
	AgentClosed      bool
	IsAssistant      bool
	PermissionBypass bool
	// Space is the conversation's work/health space ("" for none). Core
	// refuses every assistant conversation that belongs to a space.
	Space string
	// HealthSpace is the explicit health-space marker for hosts that project
	// the space kind rather than its slug.
	HealthSpace bool
	// Origin and OpenedBy are the assistant conversation's origin fields.
	// Replies from these conversations leave the apps, and a conversation
	// opened by another extension never attends.
	Origin   string
	OpenedBy string
	// RecordingID is the meeting being fed. A room is exempt from the guest
	// refusal only when the session book says it belongs to this recording.
	RecordingID string
	// Agent capability gate (meeting_attendee.go): a non-assistant Agent with
	// a source kind but no send capability cannot take messages.
	SourceKind string
	CapsNil    bool
	CapsSend   bool
}

// AttendeeFacts is the exported alias.
type AttendeeFacts = attendeeFacts

// attendeeNeverOrigins mirrors the Core origins whose replies leave the apps.
func attendeeNeverOrigin(origin string) bool {
	switch origin {
	case "lark_agent", "channel", "extension", "inbox":
		return true
	}
	return false
}

// AttendeeVerdict applies the exact attendeeVerdict precedence from
// meeting_attendee.go: not ours -> not_allowed; offline/missing ->
// unavailable; assistant permission/origin gates -> not_allowed/unavailable;
// agent capability/status gates -> unavailable; busy signals -> busy; else "".
func AttendeeVerdict(f attendeeFacts) string {
	if !f.Ours {
		return VerdictNotAllowed
	}
	if !f.Online || !f.Found {
		return VerdictUnavailable
	}
	if f.IsAssistant {
		switch {
		case f.Guest, f.Space != "", f.HealthSpace, attendeeNeverOrigin(f.Origin), f.OpenedBy != "":
			return VerdictNotAllowed
		case f.Unknown:
			return VerdictUnavailable
		}
	}
	if f.PermissionBypass {
		return VerdictNotAllowed
	}
	if !f.IsAssistant {
		if f.Subagent || f.AgentClosed {
			return VerdictUnavailable
		}
		if f.SourceKind != "" && (f.CapsNil || !f.CapsSend) {
			return VerdictUnavailable
		}
	}
	if f.BusyStatus || f.Starting || f.Background || f.NeedsYou || f.Settling || f.Running {
		return VerdictBusy
	}
	return ""
}

// AttendeeTarget is the resolved send target.
type attendeeTarget struct {
	Machine string
	Session string
	Persona bool
}

// AttendeeTarget is the exported alias.
type AttendeeTarget = attendeeTarget

// ResolveAttendee chooses the explicit attending session when both ids are
// present, otherwise the configured main chat. Missing either id yields
// found=false.
func ResolveAttendee(explicitMachine, explicitSession, mainMachine, mainSession string) (attendeeTarget, bool) {
	if explicitMachine != "" && explicitSession != "" {
		return attendeeTarget{Machine: explicitMachine, Session: explicitSession}, true
	}
	if mainMachine != "" && mainSession != "" {
		return attendeeTarget{Machine: mainMachine, Session: mainSession}, true
	}
	return attendeeTarget{}, false
}

// CheckAttendee reads the room book and turn state to produce facts for a
// target. The caller supplies the row-derived booleans; SessionPort supplies
// guest/room and running answers. recordingID is the meeting being fed; it may
// also be supplied as f.RecordingID. Lookup failures are fail-closed: an
// assistant whose guest/room state cannot be read is Unknown (unavailable),
// and a room is exempt only for the recording that owns it.
func (s *Service) CheckAttendee(ctx context.Context, t attendeeTarget, f attendeeFacts, recordingID ...string) (string, error) {
	currentRecording := f.RecordingID
	if len(recordingID) > 0 && recordingID[0] != "" {
		currentRecording = recordingID[0]
	}
	if f.IsAssistant {
		if s.sessions == nil {
			f.Unknown = true
		} else if t.Session != "" {
			_, guest, err := s.sessions.GuestOf(ctx, t.Machine, t.Session)
			f.Guest = guest
			if err != nil {
				f.Unknown = true
			}
			rec, room, err := s.sessions.RoomOf(ctx, t.Machine, t.Session)
			switch {
			case err != nil:
				f.Unknown = true
			case room:
				if currentRecording != "" && rec == currentRecording {
					// This meeting's own room is exempt from the guest refusal.
					f.Guest = false
				} else {
					// Another meeting's room, or no recording context: never an
					// attendee of this meeting.
					f.Guest = true
				}
			}
		}
	}
	if s.sessions != nil && t.Session != "" {
		if running, err := s.sessions.SessionTurnRunning(ctx, t.Machine, t.Session); err == nil {
			f.Running = running
		} else {
			f.Running = true // conservative refusal on read error
		}
	}
	return AttendeeVerdict(f), nil
}
