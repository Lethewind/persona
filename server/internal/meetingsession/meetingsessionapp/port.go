package meetingsessionapp

import (
	"context"
	"time"
)

// The exact settings keys the pre-domain books used. They stay byte-for-byte the same so an upgrade reads the
// existing rows and a downgrade keeps working.
const (
	TurnsKey  = "assistant.meeting_turns"
	JustMeKey = "assistant.just_me_turns"
	GuestsKey = "assistant.guests"
)

// SettingsStore is the narrow settings port the resident book needs. It is the method set the hub settings store
// already exposes, so the composition root passes the real store without an adapter. The bool result reports whether
// the key was present; the books treat a missing key as an empty map, exactly as before.
type SettingsStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
}

// Clock reads the current time for one operation. Production uses the system clock; tests inject a fixed or
// advancing clock so every timeout boundary is deterministic.
type Clock interface {
	Now() time.Time
}

// systemClock is the production Clock.
type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

// clockFunc adapts a function to Clock.
type clockFunc func() time.Time

func (f clockFunc) Now() time.Time { return f() }

// Option configures a Service at construction.
type Option func(*Service)

// WithClock injects the clock the book reads.
func WithClock(clock Clock) Option {
	return func(s *Service) {
		if clock != nil {
			s.clock = clock
		}
	}
}

// WithNow injects a simple clock function.
func WithNow(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.clock = clockFunc(now)
		}
	}
}

// WithCanonicalMachine sets the host machine-id canonicalizer used for the composite map key. Production wires the
// device registry's Canonical; the default is the identity.
func WithCanonicalMachine(canonical func(string) string) Option {
	return func(s *Service) {
		if canonical != nil {
			s.canonicalMachine = canonical
		}
	}
}

// WithSameMachine sets the host predicate for whether two machine ids name the same computer. Production wires the
// privacy-aware same-machine rule; the default is exact string equality.
func WithSameMachine(same func(a, b string) bool) Option {
	return func(s *Service) {
		if same != nil {
			s.sameMachine = same
		}
	}
}

// WithRoomCheck sets the live host predicate for whether a session is a meeting room. Until the guest/room book moves
// into this domain (PR-B3-3), the host keeps that authoritative book and supplies its read here so the turn rules'
// "a room is always a meeting turn" shortcut sees the current room state instead of this service's lazily cached
// guest rows. When unset, IsRoom reads the service's own guest book.
func WithRoomCheck(check func(session string) bool) Option {
	return func(s *Service) {
		if check != nil {
			s.roomCheck = check
		}
	}
}

// WithSaveErrorHandler receives a best-effort write failure. The mark stays in memory regardless; the handler lets
// the composition root log the failure as the previous books did.
func WithSaveErrorHandler(handle func(error)) Option {
	return func(s *Service) {
		if handle != nil {
			s.onSaveError = handle
		}
	}
}

// Reader is the narrow in-process read seam PR-B3-2 uses for the hot paths (session compaction, automatic refresh,
// memory dreams and urgent calls). Every method is safe to call concurrently and never touches the wire. A settings
// read failure applies the conservative default: a Just me turn is taken as present (the turn may be private), a
// meeting turn is taken as started for the push/triage reads and running for tool refusal, and a room is not assumed.
type Reader interface {
	// TurnNow reports a meeting turn seen started (or a meeting room), for pushes, triage and task views.
	TurnNow(machine, session string) bool
	// JustMeNow reports a Just me turn inside its visibility window; true when the book cannot be read.
	JustMeNow(machine, session string) bool
	// IsRoom reports whether the session is a meeting room on any machine; false when the book cannot be read.
	IsRoom(session string) bool
}
