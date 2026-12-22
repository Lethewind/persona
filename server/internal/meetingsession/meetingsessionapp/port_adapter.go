package meetingsessionapp

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionadapt"
	"github.com/nwverse/persona/server/internal/meetingsessionwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ErrPortServiceUnavailable is the fail-closed answer a PortAdapter gives when it was bound to no resident book.
var ErrPortServiceUnavailable = errors.New("meeting session service is not configured")

// PortAdapter binds the one resident Service to the domain-neutral, scalar-only session port the recording extension
// defines (server/extensions/recording/sessionport.Port). It is a thin forwarding binding: it owns no state, lock or
// rule of its own and delegates every call to the same Service the assistant wires, so the extension and the manager
// hot paths share one in-process book. It deliberately does not import the extension port: the method set matches it
// structurally, and the composition root asserts the binding. The stopped session row's status string is mapped here
// through the Core adapter's vocabulary; only the update time and status cross the port, never a proto row.
//
// The adapter lives in the application package (not meetingsessionadapt) because the adapter layer may not import the
// application layer and meetingsessionapp already imports meetingsessionadapt; placing it here avoids that cycle.
type PortAdapter struct {
	svc              *Service
	defaultRoomTools func() []string
}

// NewPortAdapter binds the port to the resident book. A nil service yields a fail-closed adapter whose read and write
// calls answer the unavailable error (or their conservative zero value); NewPortAdapter never builds a second book.
func NewPortAdapter(svc *Service, defaultRoomTools func() []string) *PortAdapter {
	return &PortAdapter{svc: svc, defaultRoomTools: defaultRoomTools}
}

func (a *PortAdapter) SessionTurnSent(ctx context.Context, machine, session, domain string, persona bool) (time.Time, error) {
	if a.svc == nil {
		return time.Time{}, ErrPortServiceUnavailable
	}
	return a.svc.TurnSent(ctx, machine, session, domain, persona)
}

func (a *PortAdapter) SessionTurnUnsent(machine, session string, at time.Time) {
	if a.svc == nil {
		return
	}
	a.svc.TurnUnsent(machine, session, at)
}

func (a *PortAdapter) SessionTurnStopped(machine, session string, stoppedAt time.Time, stoppedStatus string, restarted bool) bool {
	if a.svc == nil {
		return false
	}
	status := meetingsessionadapt.StopStatusFromSessionStatus(stoppedStatus)
	return a.svc.TurnStopped(machine, session, status, stoppedAt, restarted)
}

func (a *PortAdapter) SessionTurnRunning(ctx context.Context, machine, session string) (bool, error) {
	if a.svc == nil {
		return false, ErrPortServiceUnavailable
	}
	return a.svc.TurnRunning(ctx, machine, session)
}

func (a *PortAdapter) SessionTurnAgentRunning(ctx context.Context, machine string) (bool, error) {
	if a.svc == nil {
		return false, ErrPortServiceUnavailable
	}
	return a.svc.TurnAgentRunning(ctx, machine)
}

func (a *PortAdapter) SessionJustMeMark(machine, session string) func() {
	if a.svc == nil {
		return func() {}
	}
	return a.svc.JustMeMark(machine, session)
}

// SessionJustMeMarkE is the fail-closed mark used by the recording bridge. A missing resident book or a persistence
// error is returned before the extension starts a private send.
func (a *PortAdapter) SessionJustMeMarkE(machine, session string) (func(), error) {
	if a.svc == nil {
		return nil, ErrPortServiceUnavailable
	}
	return a.svc.JustMeMarkE(machine, session)
}

func (a *PortAdapter) GuestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	if a.svc == nil {
		return nil, false, ErrPortServiceUnavailable
	}
	return a.svc.GuestOf(ctx, machine, session)
}

func (a *PortAdapter) RoomOf(ctx context.Context, machine, session string) (string, bool, error) {
	if a.svc == nil {
		return "", false, ErrPortServiceUnavailable
	}
	return a.svc.RoomOf(ctx, machine, session)
}

func (a *PortAdapter) GuestSetRoom(ctx context.Context, machine, id, domain string, tools ...string) error {
	if a.svc == nil {
		return ErrPortServiceUnavailable
	}
	if len(tools) == 0 && a.defaultRoomTools != nil {
		tools = a.defaultRoomTools()
	}
	rec := meetingsessionwire.GuestRecord{
		MachineID: wireids.MachineID(machine),
		Tools:     slices.Clone(tools),
		Kind:      meetingsessionwire.GuestKindMeeting,
		DomainID:  meetingsessionwire.DomainID(domain),
	}
	return a.svc.PutGuest(ctx, id, rec)
}

func (a *PortAdapter) GuestDrop(ctx context.Context, id string) error {
	if a.svc == nil {
		return ErrPortServiceUnavailable
	}
	return a.svc.DropGuest(ctx, id)
}

func (a *PortAdapter) IsRoom(session string) bool {
	if a.svc == nil {
		return false
	}
	return a.svc.IsRoom(session)
}
