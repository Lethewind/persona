package meetingsessionapp

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/meetingsession"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionadapt"
	"github.com/nwverse/persona/server/internal/meetingsessionwire"
)

// saveTimeout bounds a best-effort settings write, matching the previous books' five-second timeout.
const saveTimeout = 5 * time.Second

// loadTimeout bounds the one-time first read of a settings book while the service mutex is held. The pre-domain Just
// me book bounded this read at five seconds (modules/recording/meeting_justme.go justMeLocked); a stalled settings
// store must not block the hot reads indefinitely. The other two books get the same bound so no first load can hang
// the mutex.
const loadTimeout = 5 * time.Second

// loadContext derives a bounded context for a first settings read from the caller's context. The bound is a field so
// tests can shorten the real timer; production always uses loadTimeout.
func (s *Service) loadContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, s.loadTimeout)
}

// Service is the resident meeting-session hot-state book. It owns the three settings maps and their lazy load and
// sweep. Every field is unexported; the zero Service is not usable, and NewService is the only constructor.
type Service struct {
	store SettingsStore
	clock Clock

	canonicalMachine func(string) string
	sameMachine      func(a, b string) bool
	onSaveError      func(error)

	// loadTimeout bounds a first settings read; NewService sets it to loadTimeout.
	loadTimeout time.Duration

	mu sync.Mutex

	turnsLoaded bool
	justLoaded  bool
	guestLoaded bool

	turns  map[string]*meetingsessionwire.TurnRecord
	justMe map[string]*meetingsessionwire.JustMeRecord
	guests map[string]*meetingsessionwire.GuestRecord

	// justMeProvisional tracks active unstarted provisional marks installed by JustMeMarkE so overlapping rollbacks
	// never resurrect a rolled-back sibling provisional mark and always restore either an active non-rolled-back
	// provisional ancestor or the pre-provisional record. Every pointer key is removed when promoted, swept, or rolled
	// back, keeping the map bounded to active provisional marks.
	justMeProvisional map[*meetingsessionwire.JustMeRecord]*justMeProvNode

	// captures is the in-memory one-way projection of active capture sources, keyed by domain id. It is never
	// persisted: the capture port's authoritative lists and lifecycle events rebuild it. captureRev is the monotonic
	// revision assigned to every projection change.
	captures   map[meetingsessionwire.DomainID]*meetingsessionwire.CaptureProjection
	captureRev int64

	// captureArtifacts records the stable artifact numbers already counted per domain. UpsertArtifact's bool is a
	// material-change flag rather than a creation flag, so this set keeps repeated edits of one artifact from
	// inflating ArtifactCount. It is aligned with each authoritative LiveSnapshot and dropped with the projection.
	captureArtifacts map[meetingsessionwire.DomainID]map[int]struct{}
}

// justMeProvNode records the provisional lineage for one JustMeMarkE call. All fields are unexported and accessed only
// under Service.mu.
type justMeProvNode struct {
	prev       *meetingsessionwire.JustMeRecord
	base       *meetingsessionwire.JustMeRecord
	rolledBack bool
}

// NewService builds the resident book over store. A nil store keeps the marks in memory only (the previous books
// tolerated a missing store the same way).
func NewService(store SettingsStore, options ...Option) *Service {
	s := &Service{
		store:             store,
		clock:             systemClock{},
		loadTimeout:       loadTimeout,
		canonicalMachine:  func(machine string) string { return machine },
		sameMachine:       func(a, b string) bool { return a == b },
		justMeProvisional: map[*meetingsessionwire.JustMeRecord]*justMeProvNode{},
		captures:          map[meetingsessionwire.DomainID]*meetingsessionwire.CaptureProjection{},
		captureArtifacts:  map[meetingsessionwire.DomainID]map[int]struct{}{},
	}
	for _, option := range options {
		option(s)
	}
	return s
}

// Now is the injected clock as a core instant.
func (s *Service) Now() instant.Instant { return instant.At(s.clock.Now()) }

// machineKey is the composite map key: the canonical machine id, a slash and the session id.
func (s *Service) machineKey(machine, session string) string {
	return s.canonicalMachine(machine) + "/" + session
}

// canonicalEntryKey derives the current canonical "<machine>/<session>" key for a stored map entry. It splits the
// existing map key first so multi-hop absorptions advance from the key's current machine id, falling back to the row's
// MachineID and SessionID when the key has no separator or an empty component.
func (s *Service) canonicalEntryKey(key, machine, session string) string {
	if km, ks, ok := strings.Cut(key, "/"); ok {
		if km != "" {
			machine = km
		}
		if ks != "" {
			session = ks
		}
	}
	if machine == "" && session == "" {
		return key
	}
	return s.machineKey(machine, session)
}

// loadTurnsLocked reads the turn book once and sweeps it at the current clock. The mutex is held.
func (s *Service) loadTurnsLocked(ctx context.Context) error {
	if !s.turnsLoaded {
		m := map[string]*meetingsessionwire.TurnRecord{}
		if s.store != nil {
			readCtx, cancel := s.loadContext(ctx)
			defer cancel()
			if _, err := s.store.Setting(readCtx, TurnsKey, &m); err != nil {
				return fmt.Errorf("meeting turns unreadable: %w", err)
			}
		}
		if m == nil {
			m = map[string]*meetingsessionwire.TurnRecord{}
		}
		s.turns = m
		s.turnsLoaded = true
	}
	s.sweepTurnsLocked(s.Now())
	return nil
}

// loadJustMeLocked reads the Just me book once and sweeps it. The mutex is held; false is returned when it cannot be
// read, which callers translate into the conservative Just me answer.
func (s *Service) loadJustMeLocked(ctx context.Context) error {
	if !s.justLoaded {
		m := map[string]*meetingsessionwire.JustMeRecord{}
		if s.store != nil {
			readCtx, cancel := s.loadContext(ctx)
			defer cancel()
			if _, err := s.store.Setting(readCtx, JustMeKey, &m); err != nil {
				return fmt.Errorf("just me turns unreadable: %w", err)
			}
		}
		if m == nil {
			m = map[string]*meetingsessionwire.JustMeRecord{}
		}
		s.justMe = m
		s.justLoaded = true
	}
	s.sweepJustMeLocked(s.Now())
	return nil
}

// loadGuestsLocked reads the guest book once. It does not sweep: the 30-day retention runs on a guest put, as before.
func (s *Service) loadGuestsLocked(ctx context.Context) error {
	if s.guestLoaded {
		return nil
	}
	m := map[string]*meetingsessionwire.GuestRecord{}
	if s.store != nil {
		readCtx, cancel := s.loadContext(ctx)
		defer cancel()
		if _, err := s.store.Setting(readCtx, GuestsKey, &m); err != nil {
			return fmt.Errorf("guest conversations unreadable: %w", err)
		}
	}
	if m == nil {
		m = map[string]*meetingsessionwire.GuestRecord{}
	}
	for key, rec := range m {
		if rec == nil {
			delete(m, key)
		}
	}
	s.guests = m
	s.guestLoaded = true
	return nil
}

// decodeTurn converts a persisted row to the core mark; a malformed row yields a failure the caller skips.
func decodeTurn(rec meetingsessionwire.TurnRecord) (meetingsession.Turn, meetingsession.Fail) {
	return outcome.Unpack(meetingsessionadapt.TurnFromRecord(rec))
}

// decodeJustMe converts a persisted Just me row to the core mark.
func decodeJustMe(rec meetingsessionwire.JustMeRecord) (meetingsession.JustMe, meetingsession.Fail) {
	return outcome.Unpack(meetingsessionadapt.JustMeFromRecord(rec))
}

// sweepTurnsLocked applies the pure expiry rule to every turn and re-keys entries whose machine was absorbed. The
// mutex is held.
func (s *Service) sweepTurnsLocked(now instant.Instant) {
	for key, rec := range s.turns {
		if rec == nil {
			delete(s.turns, key)
			continue
		}
		turn, fail := decodeTurn(*rec)
		if fail != nil {
			continue // a row the core rejects is left untouched rather than silently dropped
		}
		switch action := meetingsession.TurnSweep(turn, now); {
		case action.IsDrop():
			delete(s.turns, key)
		case action.IsCloseRunMax():
			next := turn.EndAt(now)
			row := meetingsessionadapt.TurnToRecord(next)
			s.turns[key] = &row
		}
	}
	s.rekeyTurnsLocked()
}

// rekeyTurnsLocked moves turn entries whose stored map key uses an absorbed machine id to their current canonical key.
// Collisions deterministically keep the entry with the newer SentAt. The mutex is held.
func (s *Service) rekeyTurnsLocked() {
	var stale []string
	for key, rec := range s.turns {
		if rec == nil {
			delete(s.turns, key)
			continue
		}
		if s.canonicalEntryKey(key, string(rec.MachineID), string(rec.SessionID)) != key {
			stale = append(stale, key)
		}
	}
	slices.Sort(stale)
	for _, oldKey := range stale {
		rec := s.turns[oldKey]
		delete(s.turns, oldKey)
		canonKey := s.canonicalEntryKey(oldKey, string(rec.MachineID), string(rec.SessionID))
		if existing := s.turns[canonKey]; existing == nil || rec.SentAt.After(existing.SentAt) {
			s.turns[canonKey] = rec
		}
	}
}

// sweepJustMeLocked applies the pure Just me expiry rule and re-keys entries whose machine was absorbed. The mutex is
// held.
func (s *Service) sweepJustMeLocked(now instant.Instant) {
	for key, rec := range s.justMe {
		if rec == nil {
			delete(s.justMe, key)
			continue
		}
		mark, fail := decodeJustMe(*rec)
		if fail != nil {
			continue
		}
		if meetingsession.JustMeSweep(mark, now).IsDrop() {
			s.pruneJustMeProvisionalLocked(rec)
			delete(s.justMe, key)
		}
	}
	s.rekeyJustMeLocked()
}

// rekeyJustMeLocked moves Just-me entries whose stored map key uses an absorbed machine id to their current canonical
// key, preserving pointer identity for active undo closures. Collisions deterministically keep the entry with the newer
// SentAt. The mutex is held.
func (s *Service) rekeyJustMeLocked() {
	var stale []string
	for key, rec := range s.justMe {
		if rec == nil {
			delete(s.justMe, key)
			continue
		}
		if s.canonicalEntryKey(key, string(rec.MachineID), string(rec.SessionID)) != key {
			stale = append(stale, key)
		}
	}
	slices.Sort(stale)
	for _, oldKey := range stale {
		rec := s.justMe[oldKey]
		delete(s.justMe, oldKey)
		canonKey := s.canonicalEntryKey(oldKey, string(rec.MachineID), string(rec.SessionID))
		if existing := s.justMe[canonKey]; existing == nil || rec.SentAt.After(existing.SentAt) {
			if existing != nil {
				s.pruneJustMeProvisionalLocked(existing)
			}
			s.justMe[canonKey] = rec
		} else {
			s.pruneJustMeProvisionalLocked(rec)
		}
	}
}

// pruneJustMeProvisionalLocked drops rec and any provisional ancestors chained behind it from justMeProvisional.
// The mutex is held.
func (s *Service) pruneJustMeProvisionalLocked(rec *meetingsessionwire.JustMeRecord) {
	for cur := rec; cur != nil; {
		node, ok := s.justMeProvisional[cur]
		if !ok {
			return
		}
		delete(s.justMeProvisional, cur)
		cur = node.prev
	}
}

// saveTurnsLocked writes the turn book best effort. The mutex is held.
func (s *Service) saveTurnsLocked() {
	s.saveLocked(TurnsKey, s.turns)
}

// saveJustMeLocked writes the Just me book best effort. The mutex is held.
func (s *Service) saveJustMeLocked() {
	s.saveLocked(JustMeKey, s.justMe)
}

// saveGuestsLocked writes the guest book with a detached context, matching the previous guest save. The mutex is held.
func (s *Service) saveGuestsLocked(ctx context.Context) error {
	if s.store == nil {
		return nil
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	if err := s.store.PutSetting(sctx, GuestsKey, s.guests); err != nil {
		s.reportSaveError(err)
		return err
	}
	return nil
}

// saveLocked writes one book with a background timeout and reports any failure without losing the in-memory marks.
func (s *Service) saveLocked(key string, value any) {
	if s.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), saveTimeout)
	defer cancel()
	if err := s.store.PutSetting(ctx, key, value); err != nil {
		s.reportSaveError(err)
	}
}

func (s *Service) reportSaveError(err error) {
	if s.onSaveError != nil {
		s.onSaveError(err)
	}
}
