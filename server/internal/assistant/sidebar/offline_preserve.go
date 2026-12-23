package sidebar

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// activityFloorYear matches the year-2000 sanity floor shared across assistant activity projections
// so unset or pre-2000 timestamps are never surfaced on offline placeholders.
const activityFloorYear = 2000

// PreservedDirection describes one active conversation-backed direction that must remain visible
// in assistant conversation lists when its runtime or machine is temporarily offline.
type PreservedDirection struct {
	id           string
	machineID    string
	name         string
	fallbackName string
	createdAt    time.Time
}

// MergePreservedDirection combines a supervisor seat with its persisted direction record.
func MergePreservedDirection(id, seatMachine, seatName string, seatAt *time.Time, dirMachine, dirName, fallback string, dirAt time.Time) PreservedDirection {
	dir := PreservedDirection{
		id:           id,
		machineID:    cmp.Or(dirMachine, seatMachine),
		name:         cmp.Or(dirName, seatName),
		fallbackName: fallback,
		createdAt:    dirAt,
	}
	if dir.createdAt.IsZero() && seatAt != nil {
		dir.createdAt = *seatAt
	}
	return dir
}

// PreservedDeletion carries a deletion tombstone for a missing conversation.
type PreservedDeletion struct {
	machineID string
	sessionID string
}

// NewPreservedDeletion constructs a deletion tombstone entry for offline preservation checks.
func NewPreservedDeletion(machineID, sessionID string) PreservedDeletion {
	return PreservedDeletion{machineID: machineID, sessionID: sessionID}
}

type preservedMeta struct {
	machineID    string
	title        string
	updatedAt    time.Time
	seenAt       time.Time
	rev          int64
	tags         []string
	modelPick    *proto.ModelPick
	origin       string
	originRef    string
	openedBy     string
	queued       []string
	undelivered  []proto.UndeliveredMessage
	archived     bool
	deleted      bool
	privateSpace bool
}

type preservedRegistrationStore interface {
	ConversationRegistrations(context.Context, string) ([]db.SpaceConversation, error)
}

type preservedHistoryStore interface {
	ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error)
}

// OfflinePreserver preserves unarchived, non-deleted default-space active directions and manual
// pins as offline placeholder rows when their runtime or machine is temporarily absent from live
// node reports, and seamlessly deduplicates once live rows return.
type OfflinePreserver struct {
	machineFilter   string
	defaultMachine  string
	main            string
	background      string
	directions      []PreservedDirection
	pins            []assistantwire.ConversationPin
	includeQueues   bool
	sameMachine     func(a, b string) bool
	canonical       func(machine string) string
	store           any
	deleted         []PreservedDeletion
	isArchived      func(id string) bool
	notedSpaces     map[string]string
	bookViews       map[string]*assistantwire.SessionView
	fleetViews      map[string]assistantwire.SessionView
	seen            map[[2]string]time.Time
	feedAt          map[string]time.Time
	logical         []db.LogicalConversation
	startedAt       func(id string) time.Time
	titleMachine    func(id string) string
	physicalAliases func(machine string) []string
	normalizeTags   func([]string) *[]string
	isGuest         func(ctx context.Context, machine, id string) bool
	finalizeRow     func(*proto.Session)
	// Test-only overrides for unit testing pure merge logic without durable books.
	excludedOverride func(machine, sessionID string) bool
	lookupOverride   func(machine, sessionID string) (preservedMeta, bool)
}

// NewOfflinePreserver configures offline preservation for one conversation list pass.
// When machineFilter is non-empty (per-machine fleet decoration), emitted placeholders are
// restricted to candidates hosted on that machine and queue decoration is left to fleet passes.
func NewOfflinePreserver(
	machineFilter, defaultMachine, mainID, backgroundID string,
	directions []PreservedDirection,
	pins []assistantwire.ConversationPin,
	sameMachine func(a, b string) bool,
	canonical func(machine string) string,
) *OfflinePreserver {
	return &OfflinePreserver{
		machineFilter:  machineFilter,
		defaultMachine: defaultMachine,
		main:           mainID,
		background:     backgroundID,
		directions:     directions,
		pins:           pins,
		includeQueues:  machineFilter == "",
		sameMachine:    sameMachine,
		canonical:      canonical,
	}
}

// WithLedgers binds deletion, archive, space, logical-index, guest, and durable store snapshots.
func (p *OfflinePreserver) WithLedgers(
	store any,
	deleted []PreservedDeletion,
	isArchived func(id string) bool,
	notedSpaces map[string]string,
	logical []db.LogicalConversation,
	isGuest func(ctx context.Context, machine, id string) bool,
) *OfflinePreserver {
	p.store = store
	p.deleted = deleted
	p.isArchived = isArchived
	p.notedSpaces = notedSpaces
	p.logical = logical
	p.isGuest = isGuest
	return p
}

// WithViews binds persisted session-view, seen-time, feed-time, and tag normalization inputs.
func (p *OfflinePreserver) WithViews(
	bookViews map[string]*assistantwire.SessionView,
	fleetViews map[string]assistantwire.SessionView,
	seen map[[2]string]time.Time,
	feedAt map[string]time.Time,
	normalizeTags func([]string) *[]string,
) *OfflinePreserver {
	p.bookViews = bookViews
	p.fleetViews = fleetViews
	p.seen = seen
	p.feedAt = feedAt
	p.normalizeTags = normalizeTags
	return p
}

// WithMetaHelpers binds title/host lookup, physical alias lookup, and post-build row finalization.
func (p *OfflinePreserver) WithMetaHelpers(
	startedAt func(id string) time.Time,
	titleMachine func(id string) string,
	physicalAliases func(machine string) []string,
	finalizeRow func(*proto.Session),
) *OfflinePreserver {
	p.startedAt = startedAt
	p.titleMachine = titleMachine
	p.physicalAliases = physicalAliases
	p.finalizeRow = finalizeRow
	return p
}

type preserveCandidate struct {
	id           string
	machine      string
	name         string
	fallbackName string
	createdAt    time.Time
}

type existingIndex struct {
	assistantByID map[string]bool
	machinesByID  map[string][]string
	sameMachine   func(a, b string) bool
}

func (p *OfflinePreserver) sameMachineFn() func(a, b string) bool {
	if p.sameMachine != nil {
		return p.sameMachine
	}
	return func(a, b string) bool { return a != "" && a == b }
}

func (p *OfflinePreserver) newExistingIndex(existing []proto.Session) existingIndex {
	idx := existingIndex{
		assistantByID: make(map[string]bool, len(existing)),
		machinesByID:  make(map[string][]string, len(existing)),
		sameMachine:   p.sameMachineFn(),
	}
	for i := range existing {
		sid := existing[i].SessionID
		if sid == "" {
			continue
		}
		if existing[i].Assistant {
			idx.assistantByID[sid] = true
		}
		if m := cmp.Or(existing[i].MachineID, p.machineFilter, p.defaultMachine); m != "" {
			idx.machinesByID[sid] = append(idx.machinesByID[sid], m)
		}
	}
	return idx
}

func (idx existingIndex) has(machine, sid string) bool {
	if idx.assistantByID[sid] {
		return true
	}
	if machine == "" {
		return false
	}
	for _, m := range idx.machinesByID[sid] {
		if idx.sameMachine(m, machine) {
			return true
		}
	}
	return false
}

func (p *OfflinePreserver) collectCandidates() []preserveCandidate {
	if len(p.directions) == 0 && len(p.pins) == 0 {
		return nil
	}
	out := make([]preserveCandidate, 0, len(p.directions)+len(p.pins))
	pos := make(map[string]int, len(p.directions)+len(p.pins))
	skip := func(id string) bool {
		return id == "" || id == p.main || (p.background != "" && id == p.background)
	}
	for _, dir := range p.directions {
		id := strings.TrimSpace(dir.id)
		if skip(id) {
			continue
		}
		if _, dup := pos[id]; dup {
			continue
		}
		pos[id] = len(out)
		out = append(out, preserveCandidate{
			id:           id,
			machine:      strings.TrimSpace(dir.machineID),
			name:         strings.TrimSpace(dir.name),
			fallbackName: strings.TrimSpace(dir.fallbackName),
			createdAt:    dir.createdAt,
		})
	}
	for _, pin := range p.pins {
		id := strings.TrimSpace(string(pin.ConversationID))
		if skip(id) {
			continue
		}
		pinMachine := strings.TrimSpace(string(pin.MachineID))
		if idx, exists := pos[id]; exists {
			if out[idx].machine == "" && pinMachine != "" {
				out[idx].machine = pinMachine
			}
			continue
		}
		pos[id] = len(out)
		out = append(out, preserveCandidate{
			id:      id,
			machine: pinMachine,
		})
	}
	return out
}

// Missing returns the session IDs of active direction and pinned candidates that are currently
// absent from existing (and eligible for machineFilter when set). Callers use this fast check to
// avoid durable ledger reads when every direction and pin is already reported live.
func (p *OfflinePreserver) Missing(existing []proto.Session) []string {
	candidates := p.collectCandidates()
	if len(candidates) == 0 {
		return nil
	}
	idx := p.newExistingIndex(existing)
	var missing []string
	for _, cand := range candidates {
		if idx.has(cand.machine, cand.id) {
			continue
		}
		if p.machineFilter != "" && cand.machine != "" && !idx.sameMachine(cand.machine, p.machineFilter) {
			continue
		}
		missing = append(missing, cand.id)
	}
	return missing
}

// Preserve appends offline placeholder rows for unarchived, non-deleted active directions and
// manually pinned conversations that are absent from existing. Existing rows (including live or
// archived entries already present) always win so restoring a runtime never produces duplicates.
func (p *OfflinePreserver) Preserve(ctx context.Context, existing []proto.Session) ([]proto.Session, int) {
	candidates := p.collectCandidates()
	if len(candidates) == 0 {
		return existing, 0
	}
	same := p.sameMachineFn()
	idx := p.newExistingIndex(existing)
	lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	canon := func(machine string) string {
		if machine != "" && p.canonical != nil {
			if c := p.canonical(machine); c != "" {
				return c
			}
		}
		return machine
	}

	out := existing
	added := 0
	for _, cand := range candidates {
		if idx.has(cand.machine, cand.id) {
			continue
		}
		if p.machineFilter != "" && cand.machine != "" && !idx.sameMachine(cand.machine, p.machineFilter) {
			continue
		}
		var meta preservedMeta
		if p.lookupOverride != nil {
			meta, _ = p.lookupOverride(cand.machine, cand.id)
		} else {
			meta = p.lookupMeta(lookupCtx, cand.machine, cand.id, same)
		}
		machine := cmp.Or(cand.machine, strings.TrimSpace(meta.machineID), p.defaultMachine)
		machine = canon(machine)
		if machine == "" {
			continue
		}
		if root := p.registeredMachine(machine, cand.id, same); root != "" {
			// Another id of the same computer lists it: a copy under this one would open as a different conversation.
			if p.machineFilter != "" && p.machineFilter != root {
				continue
			}
			machine = root
		} else if p.machineFilter != "" {
			if !idx.sameMachine(machine, p.machineFilter) {
				continue
			}
			machine = p.machineFilter
		}
		if idx.has(machine, cand.id) {
			continue
		}
		if meta.deleted || meta.archived || meta.privateSpace {
			continue
		}
		if meta.origin == "aside" || meta.origin == "subagent" || meta.origin == "inbox" {
			continue
		}
		if p.isExcluded(ctx, machine, cand.id, same) {
			continue
		}
		row := proto.Session{
			MachineID:          machine,
			SessionID:          cand.id,
			Assistant:          true,
			Status:             proto.StatusOffline,
			State:              proto.StateOffline,
			Title:              cmp.Or(cand.name, strings.TrimSpace(meta.title), cand.fallbackName),
			UpdatedAt:          newestTrustworthyTime(meta.updatedAt, meta.seenAt, cand.createdAt),
			SeenAt:             meta.seenAt,
			Rev:                meta.rev,
			Origin:             meta.origin,
			OriginRef:          meta.originRef,
			OpenedBy:           meta.openedBy,
			LogicalPlaceholder: true,
		}
		if len(meta.tags) > 0 {
			tags := slices.Clone(meta.tags)
			row.Tags = &tags
		}
		if meta.modelPick != nil {
			pick := *meta.modelPick
			row.ModelPick = &pick
		}
		if p.includeQueues {
			if len(meta.queued) > 0 {
				row.Queued = slices.Clone(meta.queued)
			}
			if len(meta.undelivered) > 0 {
				kept := slices.Clone(meta.undelivered)
				row.Undelivered = &kept
			}
		}
		if p.finalizeRow != nil {
			p.finalizeRow(&row)
		}
		out = append(out, row)
		idx.assistantByID[cand.id] = true
		idx.machinesByID[cand.id] = append(idx.machinesByID[cand.id], machine)
		added++
	}
	return out, added
}

func (p *OfflinePreserver) lookupMeta(ctx context.Context, machine, id string, same func(a, b string) bool) preservedMeta {
	var meta preservedMeta
	if p.titleMachine != nil {
		meta.machineID = cmp.Or(meta.machineID, p.titleMachine(id))
	}
	if p.startedAt != nil {
		meta.noteTime(p.startedAt(id))
	}
	if bv := p.bookViews[id]; bv != nil {
		meta.machineID = cmp.Or(meta.machineID, bv.MachineID)
		meta.applyView(*bv, cmp.Or(machine, meta.machineID), same)
	}
	if fv, ok := p.fleetViews[id]; ok {
		meta.machineID = cmp.Or(meta.machineID, fv.MachineID)
		meta.applyView(fv, cmp.Or(machine, meta.machineID), same)
	}
	if p.normalizeTags != nil {
		if norm := p.normalizeTags(meta.tags); norm != nil {
			meta.tags = *norm
		} else {
			meta.tags = nil
		}
	}
	meta.noteTime(p.feedAt[id])
	host := cmp.Or(machine, meta.machineID, p.defaultMachine)
	for k, at := range p.seen {
		if k[1] == id && (host == "" || same(k[0], host)) && at.After(meta.seenAt) {
			meta.seenAt = at
		}
	}
	for i := range p.logical {
		if c := &p.logical[i]; !c.Deleted && c.SessionID == id && (host == "" || same(c.MachineID, host)) {
			meta.noteTime(c.UpdatedAt)
			meta.noteRev(c.Revision)
		}
	}
	if st, ok := p.store.(preservedRegistrationStore); ok {
		if regs, err := st.ConversationRegistrations(ctx, id); err == nil {
			for _, reg := range regs {
				if reg.SessionID == id {
					meta.applyRegistration(host, reg.MachineID, reg.Title, reg.Space, reg.Activity, reg.Revision, reg.Archived, reg.Deleted, same)
				}
			}
		}
	}
	if meta.rev == 0 {
		if hs, ok := p.store.(preservedHistoryStore); ok {
			if h := cmp.Or(machine, meta.machineID, p.defaultMachine); h != "" {
				aliases := []string{h}
				if p.physicalAliases != nil {
					if got := p.physicalAliases(h); len(got) > 0 {
						aliases = got
					}
				}
				for _, alias := range aliases {
					if hist, err := hs.ConversationHistory(ctx, alias, id); err == nil && hist != nil {
						meta.noteRev(hist.Revision)
					}
				}
			}
		}
	}
	return meta
}

func relatedSpaceIDs(logical []db.LogicalConversation, ids ...string) ([]string, bool) {
	out := slices.Clone(ids)
	hasLogical := false
	for i := range logical {
		c := &logical[i]
		related := slices.Contains(ids, c.SessionID)
		if !related {
			for _, seg := range c.Segments {
				if slices.Contains(ids, seg.SessionID) {
					related = true
					break
				}
			}
		}
		if related {
			hasLogical = true
			out = logicalrow.ConversationSpaceIDs(c, out...)
		}
	}
	return out, hasLogical
}

func (p *OfflinePreserver) isExcluded(ctx context.Context, machine, id string, same func(a, b string) bool) bool {
	if p.excludedOverride != nil {
		return p.excludedOverride(machine, id)
	}
	if p.isArchived != nil && p.isArchived(id) {
		return true
	}
	ids, hasLogical := relatedSpaceIDs(p.logical, id)
	if hasLogical {
		space, known := logicalrow.ChooseSpace(ids, "", p.notedSpaces, func(string) int { return 0 })
		if !known || space != "" {
			return true
		}
	} else if p.notedSpaces[id] != "" {
		return true
	}
	for _, row := range p.deleted {
		if row.sessionID == id && (row.machineID == "" || same(row.machineID, machine)) {
			return true
		}
	}
	for i := range p.logical {
		c := &p.logical[i]
		if c.Deleted && c.SessionID == id && same(c.MachineID, machine) {
			return true
		}
		for _, seg := range c.Segments {
			if seg.SessionID == id && (seg.SessionID != c.SessionID || !same(seg.MachineID, c.MachineID)) {
				return true
			}
		}
	}
	return p.isGuest != nil && p.isGuest(ctx, machine, id)
}

// registeredMachine is the id conversation id is registered under on machine's computer, "" when it is not registered.
func (p *OfflinePreserver) registeredMachine(machine, id string, same func(a, b string) bool) string {
	for i := range p.logical {
		if c := &p.logical[i]; !c.Deleted && c.SessionID == id && same(c.MachineID, machine) {
			return c.MachineID
		}
	}
	return ""
}

func (m *preservedMeta) noteTime(t time.Time) {
	if !t.IsZero() && t.Year() >= activityFloorYear && (m.updatedAt.IsZero() || t.After(m.updatedAt)) {
		m.updatedAt = t
	}
}

func (m *preservedMeta) noteRev(rev int64) {
	if rev > m.rev {
		m.rev = rev
	}
}

func (m *preservedMeta) applyView(v assistantwire.SessionView, machine string, sameMachine func(a, b string) bool) {
	if v.MachineID != "" && machine != "" && sameMachine != nil && !sameMachine(machine, v.MachineID) {
		return
	}
	if v.Archived {
		m.archived = true
	}
	if v.Title != "" {
		m.title = v.Title
	}
	if len(v.Tags) > 0 {
		m.tags = v.Tags
	}
	if v.ModelPick != nil {
		m.modelPick = v.ModelPick
	}
	if v.Origin != "" {
		m.origin, m.originRef, m.openedBy = v.Origin, v.OriginRef, v.OpenedBy
	}
	if len(v.Queued) > 0 {
		m.queued = v.Queued
	}
	if len(v.Undelivered) > 0 {
		m.undelivered = v.Undelivered
	}
}

func (m *preservedMeta) applyRegistration(machine, regMachine, regTitle, regSpace string, activity time.Time, rev int64, archived, deleted bool, sameMachine func(a, b string) bool) {
	if regSpace != "" {
		m.privateSpace = true
	}
	if archived {
		m.archived = true
	}
	if regMachine != "" && machine != "" && sameMachine != nil && !sameMachine(regMachine, machine) {
		return
	}
	if deleted {
		m.deleted = true
	}
	m.machineID = cmp.Or(m.machineID, regMachine)
	m.title = cmp.Or(m.title, regTitle)
	m.noteTime(activity)
	m.noteRev(rev)
}

func newestTrustworthyTime(times ...time.Time) time.Time {
	var best time.Time
	for _, t := range times {
		if !t.IsZero() && t.Year() >= activityFloorYear && (best.IsZero() || t.After(best)) {
			best = t
		}
	}
	return best
}
