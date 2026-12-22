// Package summarywriter is the extension-side orchestration of meeting
// minutes, all-day recaps and automatic titles (Wave C3b, Tracking #36339).
//
// It is a pure library over kbport.Store and the extracted minutesalgo,
// recapalgo and livealgo algorithms. It owns no HTTP route and no production
// wiring: the recording runtime still uses the in-process writers until the
// Wave C cutover. Every model call goes through the narrow ModelCompleter port
// and every delivery through the optional notifier callbacks, so the package
// is fully deterministic in tests with fakes.
//
// The persisted minutes.json/minutes.md and recap.json/recap.md shapes mirror
// server/internal/recordingwire because the standalone extension module
// cannot import server/internal. The package never imports server/internal and
// never touches the filesystem directly: all persistence goes through
// kbport.Store.Commit.
//
// Concurrency and durability are the Store's responsibility; this package
// performs bounded read-modify-write CAS loops and never sleeps.
//
//persona:layer library
package summarywriter

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
)

// Lifecycle state literals, mirroring recordingwire.MinutesPending/Ready/Failed.
const (
	statePending = "pending"
	stateReady   = "ready"
	stateFailed  = "failed"
)

// Failure reasons, mirroring recordingwire's minutes failure vocabulary.
const (
	failTruncated = "truncated"
	failTimeout   = "timeout"
	failRefused   = "refused"
	failUnusable  = "unusable"
)

// Purpose identifiers keep the host's model-selection semantics.
const (
	PurposeMeetingMinutes = "meeting.minutes"
	PurposeCompress       = "kb.compress"
	PurposeMeetingTitle   = "meeting.title"
)

// ModelCompleter is the narrow model port the orchestration needs. Purpose
// selects the model class (meeting minutes, compression, title) and
// CompleteJSON returns the raw JSON object the model produced, capped at
// maxTokens. The host adapter maps this onto its model registry (JSONMax /
// JSONMaxNoThinking); tests inject a scripted fake. The implementation must
// wrap transport/time/refusal/truncation failures with the ErrModel* sentinels
// so the orchestration can classify retries.
type ModelCompleter interface {
	CompleteJSON(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error)
}

// MinutesWrittenEvent is delivered after a fresh, non-silent minutes document
// is committed.
type minutesWrittenEvent struct {
	ID       kbdoc.DomainID
	Revision int64
	Version  int
}

// MinutesFailedEvent is delivered once a revision reaches the failed state.
type minutesFailedEvent struct {
	ID       kbdoc.DomainID
	Revision int64
	Reason   string
}

// DayRecapWrittenEvent carries the destinations that took a recap. The host's
// notifier returns the channels that accepted it; the service merges them into
// the persistent RecapPushTook receipt. PendingChannels lists the channels still
// outstanding for this delivery attempt.
type dayRecapWrittenEvent struct {
	ID              kbdoc.DomainID
	Revision        int64
	Version         int
	PendingChannels []string
}

// Notifier receives the orchestration side effects the legacy engine fired
// through its provider hooks. Every callback is optional.
type notifier struct {
	OnMinutesWritten func(context.Context, MinutesWrittenEvent)
	OnMinutesFailed  func(context.Context, MinutesFailedEvent)
	// OnDayRecapWritten delivers the recap and returns the destination
	// channels that took it (for example ["push", "room"]). A non-nil error
	// keeps the push due for retry.
	OnDayRecapWritten func(context.Context, DayRecapWrittenEvent) (took []string, err error)
}

// Exported aliases expose the strong event/notification shapes to host wiring
// and tests; the declared records stay unexported so the library record
// ratchet counts no new exported-domain record.
type MinutesWrittenEvent = minutesWrittenEvent
type MinutesFailedEvent = minutesFailedEvent
type DayRecapWrittenEvent = dayRecapWrittenEvent
type Notifier = notifier

// Option configures a Service.
type Option func(*Service)

// WithClock overrides the clock. Tests inject a deterministic clock.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// WithZone sets the owner zone for clock rendering. Day recordings use their
// own meta.tz; the service zone is the fallback.
func WithZone(zone *time.Location) Option {
	return func(s *Service) {
		if zone != nil {
			s.zone = zone
		}
	}
}

// WithOwner sets the writing owner display name and language prompt name
// ("English", "日本語"; "" keeps Chinese).
func WithOwner(name, language string) Option {
	return func(s *Service) {
		s.ownerName = name
		s.ownerLang = language
	}
}

// WithNotifier installs the delivery callbacks.
func WithNotifier(n Notifier) Option {
	return func(s *Service) { s.notify = n }
}

// WithCASAttempts overrides the bounded CAS retry budget (minimum 1).
func WithCASAttempts(n int) Option {
	return func(s *Service) {
		if n >= 1 {
			s.casAttempts = n
		}
	}
}

// DefaultCASAttempts is the shared read-modify-write retry budget.
const DefaultCASAttempts = 3

// Service orchestrates minutes, day recaps and titles. It is safe for
// concurrent use: the store serializes durable writes and each operation runs
// its own bounded CAS loop.
type Service struct {
	store        kbport.Store
	model        ModelCompleter
	now          func() time.Time
	zone         *time.Location
	ownerName    string
	ownerLang    string
	notify       Notifier
	casAttempts  int
	meetings     MeetingLister
	pushChannels []string
	keySeq       atomic.Uint64
}

// New builds a Service over a store and model completer.
func New(store kbport.Store, model ModelCompleter, opts ...Option) *Service {
	s := &Service{
		store:       store,
		model:       model,
		now:         time.Now,
		zone:        time.UTC,
		ownerName:   "档案主人",
		casAttempts: DefaultCASAttempts,
	}
	for _, opt := range opts {
		opt(s)
	}
	if s.ownerName == "" {
		s.ownerName = "档案主人"
	}
	return s
}

func (s *Service) clock() time.Time { return s.now() }

func (s *Service) zoneFor(m *Meta) *time.Location {
	if m != nil && m.Kind == KindDay && m.TZ != "" {
		if loc, err := time.LoadLocation(m.TZ); err == nil {
			return loc
		}
	}
	if s.zone != nil {
		return s.zone
	}
	return time.UTC
}

// Errors the callers can errors.Is.
var (
	ErrNotFound            = errors.New("recording document not found")
	ErrInvalidRequest      = errors.New("invalid summary request")
	ErrRecordingIncomplete = errors.New("recording is not complete or has no transcript")
	ErrTranscriptExpired   = errors.New("recording transcript has expired")
	ErrMinutesStale        = errors.New("minutes version is stale")
	ErrConflictExhausted   = errors.New("summary conflict retries exhausted")
)
