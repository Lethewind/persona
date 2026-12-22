package meetingroom

import (
	"context"
	"time"
)

// Option configures a Service.
type Option func(*config)

type config struct {
	sessions         Sessions
	docs             Docs
	summaries        Summaries
	titles           Titles
	agents           AgentPort
	settings         Settings
	followupFinder   FollowupFinder
	notifier         Notifier
	clock            Clock
	events           EventSink
	sameMachine      machineComparer
	classifyDelivery func(error) bool
}

// Config is the exported alias of the option configuration record. Hosts
// normally use the With… constructors rather than constructing one.
type Config = config

// WithSessions injects the session book (sessionport.Port).
func WithSessions(p Sessions) Option {
	return func(c *config) { c.sessions = p }
}

// WithDocs injects the document writer seam.
func WithDocs(d Docs) Option {
	return func(c *config) { c.docs = d }
}

// WithSummaries injects the minutes orchestration seam.
func WithSummaries(s Summaries) Option {
	return func(c *config) { c.summaries = s }
}

// WithTitles injects the title sweep seam.
func WithTitles(t Titles) Option {
	return func(c *config) { c.titles = t }
}

// WithAgents injects the strong-typed node/agent command seam.
func WithAgents(a AgentPort) Option {
	return func(c *config) { c.agents = a }
}

// WithSettings injects host settings.
func WithSettings(s Settings) Option {
	return func(c *config) { c.settings = s }
}

// WithFollowupFinder injects the narrow pending-follow-up existence lookup.
func WithFollowupFinder(f FollowupFinder) Option {
	return func(c *config) { c.followupFinder = f }
}

// WithFollowupLookup is an alias of WithFollowupFinder.
func WithFollowupLookup(f FollowupFinder) Option {
	return WithFollowupFinder(f)
}

// WithNotifier injects push/event delivery.
func WithNotifier(n Notifier) Option {
	return func(c *config) { c.notifier = n }
}

// WithClock injects a deterministic clock.
func WithClock(c Clock) Option {
	return func(cfg *config) { cfg.clock = c }
}

// WithEventSink subscribes to structured meeting events.
func WithEventSink(s EventSink) Option {
	return func(c *config) { c.events = s }
}

// WithSameMachine overrides machine identity comparison (host alias-aware
// comparator). Tests inject exact equality.
func WithSameMachine(f machineComparer) Option {
	return func(c *config) { c.sameMachine = f }
}

// WithDeliveryClassifier injects the host's real rpc classification for
// sendNotDelivered (the Core rpc.Error code set).
func WithDeliveryClassifier(f func(error) bool) Option {
	return func(c *config) { c.classifyDelivery = f }
}

// Service is the meeting room orchestration root. It is safe for concurrent
// use; per-room state lives in the slot registry and the guard.
type Service struct {
	sessions         Sessions
	docs             Docs
	summaries        Summaries
	titles           Titles
	agents           AgentPort
	settings         Settings
	followupFinder   FollowupFinder
	notifier         Notifier
	clock            Clock
	events           EventSink
	sameMachine      machineComparer
	classifyDelivery func(error) bool

	rooms     *roomRegistry
	asks      *askBook
	guard     *meetingGuard
	handoffs  *handoffBook
	followups *followupBook
	ends      *endBook
	coalescer *eventCoalescer
}

// New builds a Service with the supplied ports.
func New(opts ...Option) *Service {
	cfg := config{clock: systemClock{}, sameMachine: defaultSameMachine}
	for _, opt := range opts {
		opt(&cfg)
	}
	s := &Service{
		sessions:         cfg.sessions,
		docs:             cfg.docs,
		summaries:        cfg.summaries,
		titles:           cfg.titles,
		agents:           cfg.agents,
		settings:         cfg.settings,
		followupFinder:   cfg.followupFinder,
		notifier:         cfg.notifier,
		clock:            cfg.clock,
		events:           cfg.events,
		sameMachine:      cfg.sameMachine,
		classifyDelivery: cfg.classifyDelivery,
		rooms:            newRoomRegistry(),
		asks:             newAskBook(),
		guard:            newMeetingGuard(),
		handoffs:         newHandoffBook(),
		followups:        newFollowupBook(),
		ends:             newEndBook(),
		coalescer:        newEventCoalescer(cfg.clock),
	}
	return s
}

// now returns the injected clock time.
func (s *Service) now() time.Time {
	if s.clock == nil {
		return time.Now()
	}
	return s.clock.Now()
}

func (s *Service) sameMachineID(a, b string) bool {
	if s.sameMachine != nil {
		return s.sameMachine(a, b)
	}
	return defaultSameMachine(a, b)
}

// emit dispatches a structured event to the optional sink and notifier.
func (s *Service) emit(ctx context.Context, ev meetingEvent) {
	if s.events != nil {
		s.events(ev)
	}
	if s.notifier != nil {
		s.notifier.MeetingEvent(ctx, ev)
	}
}
