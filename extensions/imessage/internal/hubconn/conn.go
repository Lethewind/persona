package hubconn

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Conn is the hub-side imessage connector: one picked Mac (machine, the hub machine id), its display name from the
// machines API (name), and the nodes.call caller that reaches the Mac's reader. It is the package's port of the
// built-in module's Remote (server/internal/modules/imessage/{remote,persona}.go at the pinned parity commit), with
// the connector-protocol handler added. All status state is guarded by mu; the check loop is the only writer besides
// Check calls from the status route. The inbox things/contexts/newest memory is guarded by inboxMu and fed by the
// Watch loop (watch.go); ArchiveChanges maps reader pages to the SDK archive wire types (archive.go).
type Conn struct {
	// machine is the picked Mac's hub id (config.machines[0]); "" means no Mac is picked.
	machine string
	// name returns the Mac's display name for the Chinese status words; the production closure reads the
	// MachineNamer cache and falls back to the id.
	name func() string
	// nodes reaches the Mac's imessage program through the hub's nodes.call.
	nodes NodeCaller
	// now is the injectable clock for the LastSync stamp and the inbox's seven-day window (tests fix it).
	now func() time.Time
	// zone is the user's time zone from initialize's hub.timezone (UTC when absent or unknown); the inbox
	// transcript formats message times in it, as Remote.Zone did.
	zone *time.Location

	// resolveName refreshes the machines-API name cache before each check; nil in unit tests that fix name.
	resolveName func(ctx context.Context, machine string) string

	// changed sends a connector.changed event to the hub (wire.ConnectorChangedEvent). Nil in unit tests that
	// drive look directly; the Watch loop no-ops without it.
	changed func(scope string) error

	mu     sync.Mutex
	status Status
	guide  []string
	via    string
	poke   chan struct{}

	// inboxMu guards things, contexts and newest, the memory Collect returns and the Watch loop updates. It is
	// the port of Remote's inboxMu; the status mutex mu is separate and is never held while inboxMu is taken.
	inboxMu  sync.Mutex
	things   []wire.ConnectorInboxThing
	contexts map[string]string // conversation + newest message → its last messages as text
	newest   time.Time         // the newest conversation Watch saw
}

// Config constructs a Conn.
type Config struct {
	Machine     string
	Name        func() string
	Nodes       NodeCaller
	Now         func() time.Time
	Zone        *time.Location
	ResolveName func(ctx context.Context, machine string) string
	// Changed, when set, delivers connector.changed scopes from the Watch loop to the hub. Production wires it
	// to ext.Hub.ConnectorChanged(imessagewire.ID, scope); tests record the scopes.
	Changed func(scope string) error
}

// New builds a Conn with the injected dependencies and the built-in's initial "asking" status.
func New(cfg Config) *Conn {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	name := cfg.Name
	if name == nil {
		name = func() string { return cfg.Machine }
	}
	zone := cfg.Zone
	if zone == nil {
		zone = time.UTC
	}
	c := &Conn{
		machine:     cfg.Machine,
		name:        name,
		nodes:       cfg.Nodes,
		now:         now,
		zone:        zone,
		resolveName: cfg.ResolveName,
		changed:     cfg.Changed,
		poke:        make(chan struct{}, 1),
		// The built-in NewRemote seeded the context cache; the things slice starts empty non-nil so an
		// inbox.collect before the first look answers {"things": []} rather than null.
		things:   []wire.ConnectorInboxThing{},
		contexts: map[string]string{},
	}
	if cfg.Machine == "" {
		// No Mac is picked: install the setup state synchronously. hub.go starts Run (whose first Check sets the
		// same value) asynchronously, so a connector.status arriving immediately after initialize must not observe
		// the neutral "asking" error state first.
		c.status = Status{State: StateNotConfigured, Error: noMacText}
	} else {
		// The built-in NewRemote starts in the same neutral "asking" state; the first Check (Run calls it at once)
		// replaces it with the Mac's real status.
		c.status = Status{State: StateError, Error: "正在问 " + c.name() + "…"}
	}
	return c
}

// Machine is the picked Mac's id, as configured.
func (c *Conn) Machine() string { return c.machine }

// Zone returns the time zone the hub sent in initialize (UTC default).
func (c *Conn) Zone() *time.Location { return c.zone }

// Refresh asks the check loop to run again soon (a Mac connected, or a permission may have been granted). The
// signal is coalesced: at most one pending poke.
func (c *Conn) Refresh() {
	select {
	case c.poke <- struct{}{}:
	default:
	}
}

// MachineOnline is the connector.machines.online call: the picked Mac just connected, so look again. It mirrors
// Remote.MachineOnline, which compared the event's machine id with the configured id.
func (c *Conn) MachineOnline(id string) {
	if id == c.machine {
		c.Refresh()
	}
}

// Handle is the ext.Program "connector" namespace handler: method is without the "connector." prefix the SDK strips.
// E2 implements status and machines.online; E3 adds inbox.collect and archive.changes (the Inbox memory and the
// ROWID-cursor archive batches ported from persona.go); E4 adds tools.list/tools.call (the three read tools and
// their text/JSON answers) and catalog.list/catalog.call (the subscription source catalog and inbox_things).
func (c *Conn) Handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	// A connector program with one contribution routes only its own id, as ext.Methods.For("imessage") does; the
	// conformance harness and the hub both call status with the contribution named.
	if contribution := ext.Contribution(params); contribution != "" && contribution != imessagewire.ID {
		return nil, ext.NoContribution(contribution)
	}
	switch method {
	case "status":
		return c.Status(ctx), nil
	case "machines.online":
		var p wire.ConnectorMachineParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, &ext.Error{Code: "invalid_params", Message: "machines.online: " + err.Error()}
			}
		}
		c.MachineOnline(p.Machine)
		return ext.Empty{}, nil
	case "inbox.collect":
		// From memory: the Watch loop's last look (or the not_handed clear) owns the contents.
		return wire.ConnectorCollectResult{Things: c.Collect(ctx)}, nil
	case "archive.changes":
		var p wire.ConnectorChangesParams
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, &ext.Error{Code: "invalid_params", Message: "archive.changes: " + err.Error()}
			}
		}
		batches, next, more, err := c.ArchiveChanges(ctx, p.Cursor, p.Limit)
		if err != nil {
			return nil, err
		}
		return wire.ConnectorChangesResult{Batches: batches, Next: next, More: more}, nil
	case "tools.list":
		return c.handleToolsList()
	case "tools.call":
		return c.handleToolsCall(ctx, params)
	case "catalog.list":
		return c.handleCatalogList(ctx)
	case "catalog.call":
		return c.handleCatalogCall(ctx, params)
	default:
		return nil, ext.UnknownMethod("connector." + method)
	}
}

// read asks one content method of the Mac's reader through nodes.call with the connector's params, and nudges the
// status loop on the failures the built-in Remote.read nudged on (a permission, node-too-old or offline problem is
// also visible in the connector status and the settings steps). ErrNotHanded is the host's Hand-to-Persona gate and
// is deliberately not a status problem: status reads (connector.list) are never gated.
func (c *Conn) read(ctx context.Context, method string, params map[string]any, out any) error {
	err := c.nodes(ctx, c.machine, method, params, out)
	if errors.Is(err, imessagewire.ErrNoPermission) || errors.Is(err, ErrNodeTooOld) || errors.Is(err, ErrOffline) {
		c.Refresh()
	}
	return err
}
