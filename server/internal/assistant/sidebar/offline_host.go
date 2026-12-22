package sidebar

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// PreservedDirectionSnapshot is the persisted direction state needed by offline preservation.
type PreservedDirectionSnapshot struct {
	machineID    string
	name         string
	fallbackName string
	at           time.Time
	outside      bool
	ended        bool
}

// NewPreservedDirectionSnapshot copies one persisted direction record.
func NewPreservedDirectionSnapshot(machineID, name, fallbackName string, at time.Time, outside, ended bool) PreservedDirectionSnapshot {
	return PreservedDirectionSnapshot{machineID: machineID, name: name, fallbackName: fallbackName, at: at, outside: outside, ended: ended}
}

// OfflinePreserveHost binds the manager's durable books and read-only runtime snapshots.
// Its fields stay private so callers use the scoped constructors rather than assembling partial state.
type OfflinePreserveHost struct {
	store             any
	supervisors       func(context.Context) supervisionstore.Directory
	directionSnapshot func(context.Context, string) (PreservedDirectionSnapshot, bool, bool)
	deleted           func(context.Context, []string) ([]PreservedDeletion, error)
	archived          func(context.Context) (map[string]bool, error)
	notedSpaces       func(context.Context, []string) (map[string]string, error)
	logical           func(bool, ...bool) ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error)
	guest             func(context.Context, string, string) ([]string, bool, error)
	bookViews         func(context.Context) map[string]*assistantwire.SessionView
	fleetViews        func() map[string]assistantwire.SessionView
	seen              func([]string) map[[2]string]time.Time
	feedAt            func([]string) map[string]time.Time
	normalizeTags     func([]string) *[]string
	startedAt         func(string) (string, time.Time)
	titleMachine      func(context.Context, string) string
	physicalAliases   func(string) []string
	fillModel         func(*proto.Session)
	reconcileEffort   func(*proto.Session)
	sameMachine       func(string, string) bool
	canonical         func(string) string
	dedupe            func([]proto.Session) []proto.Session
}

// NewOfflinePreserveHost binds direction, identity, and machine canonicalization readers.
func NewOfflinePreserveHost(
	store any,
	supervisors func(context.Context) supervisionstore.Directory,
	directionSnapshot func(context.Context, string) (PreservedDirectionSnapshot, bool, bool),
	sameMachine func(string, string) bool,
	canonical func(string) string,
) OfflinePreserveHost {
	return OfflinePreserveHost{store: store, supervisors: supervisors, directionSnapshot: directionSnapshot,
		sameMachine: sameMachine, canonical: canonical, dedupe: func(rows []proto.Session) []proto.Session { return rows }}
}

// WithOfflineLedgers binds deletion, archive, private-space, logical-index, and guest readers.
func (h OfflinePreserveHost) WithOfflineLedgers(
	deleted func(context.Context, []string) ([]PreservedDeletion, error),
	archived func(context.Context) (map[string]bool, error),
	notedSpaces func(context.Context, []string) (map[string]string, error),
	logical func(bool, ...bool) ([]db.LogicalConversation, map[[2]string]*db.LogicalConversation, error),
	guest func(context.Context, string, string) ([]string, bool, error),
) OfflinePreserveHost {
	h.deleted, h.archived, h.notedSpaces, h.logical, h.guest = deleted, archived, notedSpaces, logical, guest
	return h
}

// WithOfflineViews binds book, fleet, seen, feed, and tag snapshots.
func (h OfflinePreserveHost) WithOfflineViews(
	bookViews func(context.Context) map[string]*assistantwire.SessionView,
	fleetViews func() map[string]assistantwire.SessionView,
	seen func([]string) map[[2]string]time.Time,
	feedAt func([]string) map[string]time.Time,
	normalizeTags func([]string) *[]string,
) OfflinePreserveHost {
	h.bookViews, h.fleetViews, h.seen, h.feedAt, h.normalizeTags = bookViews, fleetViews, seen, feedAt, normalizeTags
	return h
}

// WithOfflineMetadata binds title, alias, and final row decoration readers.
func (h OfflinePreserveHost) WithOfflineMetadata(
	startedAt func(string) (string, time.Time),
	titleMachine func(context.Context, string) string,
	physicalAliases func(string) []string,
	fillModel func(*proto.Session),
	reconcileEffort func(*proto.Session),
) OfflinePreserveHost {
	h.startedAt, h.titleMachine, h.physicalAliases, h.fillModel, h.reconcileEffort = startedAt, titleMachine, physicalAliases, fillModel, reconcileEffort
	return h
}

// WithOfflineDedupe binds the manager's authoritative conversation deduplication.
func (h OfflinePreserveHost) WithOfflineDedupe(dedupe func([]proto.Session) []proto.Session) OfflinePreserveHost {
	h.dedupe = dedupe
	return h
}

// PreserveOffline appends eligible placeholders and deduplicates a default-space result after recovery.
func PreserveOffline(ctx context.Context, machineFilter, defaultMachine, mainID, backgroundID string, pins []assistantwire.ConversationPin, existing []proto.Session, host OfflinePreserveHost) []proto.Session {
	p := NewOfflinePreserver(machineFilter, defaultMachine, mainID, backgroundID, host.directions(ctx), pins, host.sameMachine, host.canonical)
	missing := p.Missing(existing)
	if len(missing) == 0 || !host.bind(ctx, p, missing, machineFilter == "") {
		return existing
	}
	out, added := p.Preserve(ctx, existing)
	if added > 0 && machineFilter == "" {
		return host.dedupe(out)
	}
	return out
}

func (h OfflinePreserveHost) directions(ctx context.Context) []PreservedDirection {
	if h.supervisors == nil || h.directionSnapshot == nil {
		return nil
	}
	seats, err := h.supervisors(ctx).ActiveSupervisors(ctx)
	if err != nil {
		return nil
	}
	var dirs []PreservedDirection
	for _, seat := range seats {
		if !seat.IsDirection() || len(seat.Outside) > 0 {
			continue
		}
		d, loaded, found := h.directionSnapshot(ctx, seat.ID)
		if !loaded {
			return nil
		}
		if found && (d.outside || d.ended) {
			continue
		}
		dirs = append(dirs, MergePreservedDirection(seat.ID, seat.MachineID, seat.Name, seat.CreatedAt, d.machineID, d.name, d.fallbackName, d.at))
	}
	return dirs
}

func (h OfflinePreserveHost) bind(ctx context.Context, p *OfflinePreserver, missing []string, finalize bool) bool {
	if h.deleted == nil || h.archived == nil || h.notedSpaces == nil || h.logical == nil || h.guest == nil ||
		h.bookViews == nil || h.fleetViews == nil || h.seen == nil || h.feedAt == nil || h.startedAt == nil || h.titleMachine == nil {
		return false
	}
	if finalize && (h.fillModel == nil || h.reconcileEffort == nil) {
		return false
	}
	deleted, err := h.deleted(ctx, missing)
	if err != nil {
		return false
	}
	archived, err := h.archived(ctx)
	if err != nil {
		return false
	}
	logical, _, err := h.logical(false)
	if err != nil {
		return false
	}
	spaceIDs, _ := relatedSpaceIDs(logical, missing...)
	notedSpaces, err := h.notedSpaces(ctx, spaceIDs)
	if err != nil {
		return false
	}
	var finalizeRow func(*proto.Session)
	if finalize {
		finalizeRow = func(row *proto.Session) {
			h.fillModel(row)
			h.reconcileEffort(row)
		}
	}
	bookViews := h.bookViews(ctx)
	fleetViews := h.fleetViews()
	seen := h.seen(missing)
	feedAt := h.feedAt(missing)
	p.WithLedgers(h.store, deleted, func(id string) bool { return archived[id] }, notedSpaces, logical,
		func(ctx context.Context, machine, id string) bool {
			_, guest, err := h.guest(ctx, machine, id)
			return err != nil || guest
		},
	).WithViews(bookViews, fleetViews, seen, feedAt, h.normalizeTags).WithMetaHelpers(
		func(id string) time.Time { _, at := h.startedAt(id); return at },
		func(id string) string { return h.titleMachine(ctx, id) },
		h.physicalAliases, finalizeRow,
	)
	return true
}
