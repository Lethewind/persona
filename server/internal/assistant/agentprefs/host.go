// Package agentprefs is what the manager keeps of the Agents list's shared choices and of the hub's notes on the
// sessions: the Agents display settings (GET / PUT /api/v1/agents/display-settings, docs/protocol/protocol.md "Agents
// display settings": the botmux rows, the herdr tab names, the list's sort, filter, grouping and row style, Unread kept
// after it was read, and the quiet mode for Agent-introduced Unread with its cache, #19545), the hub's pinned spaces
// and sessions (Hello.Pins and fleet.pins, #18806) and the hub's notes on deleted sessions (Hello.DeletedSessions and
// fleet.deleted_sessions, #21216). It moved out of the root package (docs/server/architecture.md "The assistant root
// package"): it reaches the rest of the assistant only through its Host, and the root's fleet book holds it.
//
//persona:layer application
package agentprefs

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the component takes from the rest of the assistant: the platform's base (its store keeps the settings,
// its Hello carries manager.json's initial values, its AppCall reads the default manager's) and its routes, whether
// the assistant runs a fleet, the Live Activity it tells again, and the BotMux Owner Union ID kept with these settings
// (docs/server/architecture.md "The assistant root package"). The root's agents_display.go implements it.
type Host interface {
	platform.Base
	platform.Routes

	// FleetOn says whether the assistant runs a fleet; this manager may then be another than the default one, which
	// keeps the hub-wide settings.
	FleetOn() bool
	// UnreadChanged refreshes either the published list or the Live Activity.
	UnreadChanged(list bool)
	// BotmuxOwner is the BotMux Owner Union ID (internal/assistant/botmuxowner), read and saved with these settings.
	BotmuxOwner() Owner
}

// Owner is what the display settings read, save and hand on of the BotMux Owner Union ID; botmuxowner's Component
// answers it.
type Owner interface {
	Read(ctx context.Context) (proto.BotmuxOwnerUnionID, error)
	Save(ctx context.Context, id proto.BotmuxOwnerUnionID) error
	SyncToNodes(ctx context.Context)
}

// Component is the Agents display settings with the hub's pins and deleted-session notes. Its state is the quiet
// mode's cache and the hub's last pins and notes; the settings themselves are in the store.
type Component struct {
	host        Host
	canonical   func(string) string
	liveSession func(machine, sid string) (proto.Session, bool)
	clock       func() time.Time

	// hideAgentIntro packs (generation << 2) | state (0=unloaded, 1=off, 2=on) for lock-free reads (#19545).
	hideAgentIntro   atomic.Uint64
	hideAgentIntroAt atomic.Int64
	localKeepSeen    atomic.Bool
	keepSeenLoaded   atomic.Bool
	sharedKeepSeen   atomic.Int32                                     // 0=unset (use local), 1=false, 2=true
	localPolicy      atomic.Pointer[fleetinventory.UnreadQuietPolicy] // local fallback, warmed on reconnect
	sharedPolicy     atomic.Pointer[fleetinventory.UnreadQuietPolicy] // nil on the manager that owns display settings
	backgroundMu     sync.Mutex                                       // serialize startup reads and explicit writes

	promotedWriteMu  sync.Mutex
	promotedSnap     atomic.Pointer[map[string]unreadPromoteEntry] // nil until loaded when Store() != nil
	promotedRetrying atomic.Bool
	promotedRetryAt  atomic.Int64 // UnixNano cooldown for retryPromotedLoad
	promotedFailOpen atomic.Bool  // an unloaded snapshot answered promoted: the list told may change once loaded

	deliveryMu sync.Mutex
	deliveries atomic.Pointer[deliveryVersions]

	foldedMu sync.RWMutex
	folded   map[string]map[string]struct{}

	pinsMu sync.Mutex
	pins   *assistantwire.Pins
	// pins are the hub's, as fleet.pins handed them over last (nil: not yet).

	deletedMu  sync.RWMutex
	hubDeleted map[string]map[string]time.Time
	// hubDeleted are the hub's sessions.deleted notes by machine → conversation id → deleted_at (#21216).
}

// Option configures an agentprefs Component at construction.
type Option func(*Component)

// WithCanonicalMachine supplies the manager's canonical machine ID resolver.
func WithCanonicalMachine(fn func(string) string) Option {
	return func(c *Component) { c.canonical = fn }
}

// WithLiveSession supplies the manager's decorated active-inventory lookup (reflecting archived/deleted state).
func WithLiveSession(fn func(machine, sid string) (proto.Session, bool)) Option {
	return func(c *Component) { c.liveSession = fn }
}

// WithClock overrides the clock used for promotion timestamps and retention cutoffs (tests).
func WithClock(fn func() time.Time) Option {
	return func(c *Component) { c.clock = fn }
}

// New is the component on h.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}
