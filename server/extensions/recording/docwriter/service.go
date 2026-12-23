package docwriter

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
)

// Service is the extension-side document writer. It is safe for concurrent
// use: the kbport.Store serializes durable writes and each operation performs
// its own bounded CAS loop.
type Service struct {
	store       kbport.Store
	now         func() time.Time
	zone        *time.Location
	casAttempts int
}

// Option configures a Service.
type Option func(*Service)

// WithClock overrides the clock used for persisted timestamps. Tests inject a
// fixed clock; production leaves the real clock.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// WithZone sets the owner zone used to render clock times in transcript.md
// for non-day recordings. Day recordings resolve their own meta.tz. When
// unset the service renders in UTC; the future orchestration layer (C3b/C4a)
// supplies the owner zone from host config.
func WithZone(zone *time.Location) Option {
	return func(s *Service) {
		if zone != nil {
			s.zone = zone
		}
	}
}

// WithCASAttempts overrides the bounded CAS retry budget (minimum 1).
func WithCASAttempts(n int) Option {
	return func(s *Service) {
		if n >= 1 {
			s.casAttempts = n
		}
	}
}

// New builds a Service over a kbport.Store. The store is required; the clock
// defaults to time.Now, the zone to UTC and the CAS budget to DefaultCASAttempts.
func New(store kbport.Store, opts ...Option) *Service {
	s := &Service{store: store, now: time.Now, zone: time.UTC, casAttempts: DefaultCASAttempts}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// clock returns the current time (UTC-normalized by callers that persist it).
func (s *Service) clock() time.Time { return s.now() }

// zoneFor resolves the render zone for a meta: a day recording uses its own
// valid tz, otherwise the service's configured owner zone. An unloadable or
// empty day zone falls back to the service zone.
func (s *Service) zoneFor(m *Meta) *time.Location {
	if m != nil && m.Kind == KindDay && m.TZ != "" {
		if l, err := time.LoadLocation(m.TZ); err == nil {
			return l
		}
	}
	if s.zone != nil {
		return s.zone
	}
	return time.UTC
}

// loadMeta reads the current meta part and its record revision. A missing
// domain yields a zero Meta, revision 0 and exists=false without error, so
// callers can distinguish create (base 0) from update. A domain that exists but
// has no meta part yet yields exists=true with a zero Meta.
func (s *Service) loadMeta(ctx context.Context, id kbdoc.DomainID) (*Meta, int64, bool, error) {
	snap, err := s.store.ReadSnapshot(ctx, id, kbdoc.DocMeta)
	if err != nil {
		if IsRecordingDeleted(err) {
			return nil, 0, false, ErrRecordingDeleted
		}
		if isNotFound(err) {
			return &Meta{ID: RecordID(id)}, 0, false, nil
		}
		return nil, 0, false, err
	}
	m := &Meta{ID: RecordID(id)}
	for _, p := range snap.Parts {
		if p.Kind == kbdoc.DocMeta && len(p.Content) > 0 {
			if err := json.Unmarshal(p.Content, m); err != nil {
				return nil, 0, true, err
			}
		}
	}
	if m.ID == "" {
		m.ID = RecordID(id)
	}
	return m, snap.Revision, true, nil
}

// loadSegments reads the current segments.json content. A missing part yields
// nil, nil (the historical absent-segments case).
func (s *Service) loadSegments(ctx context.Context, id kbdoc.DomainID) ([]Segment, error) {
	part, err := s.store.ReadPart(ctx, id, kbdoc.DocSegments)
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	if len(part.Content) == 0 {
		return nil, nil
	}
	var segs []Segment
	if err := json.Unmarshal(part.Content, &segs); err != nil {
		return nil, err
	}
	return segs, nil
}

// encodeMeta renders meta.json in the legacy indented shape with a trailing
// newline. The Core re-serializes on commit; matching the bytes keeps replay
// goldens direct.
func encodeMeta(m *Meta) ([]byte, error) {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// encodeSegments renders segments.json in the legacy indented shape. A nil
// slice is encoded as an empty array to match nonNilSegments.
func encodeSegments(segs []Segment) ([]byte, error) {
	if segs == nil {
		segs = []Segment{}
	}
	raw, err := json.MarshalIndent(segs, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// domainID validates and converts a record id. The Store validates too; this
// gives the writer a strong, early error before any read.
func domainID[T ~string](id T) (kbdoc.DomainID, error) {
	did := kbdoc.DomainID(id)
	if err := kbdoc.ValidateDomainID(did); err != nil {
		return "", validationError(nil, "invalid recording id: %s", err.Error())
	}
	return did, nil
}
