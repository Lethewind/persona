// Package bot receives and sends the Lark bot's messages over the app's long connection and hands the host
// channel protocol the owner and visitor events. It understands only Lark identities, events and cards;
// the host owns pairing, authorization, conversations and decisions.
//
// The candidate is not registered and program.go does not start this package yet: there is no entry point
// until the host's bot ownership handoff lands (see the task's handoff notes). Tests exercise the package
// with a platform fake and a fake host.
//
//persona:layer application
package bot

import (
	"context"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
)

// Platform is what the Lark app client provides. *larkauth.Client implements it. There is no second token
// store or refresh service: the app secret stays with the extension and the host keeps user refresh tokens.
type Platform interface {
	Endpoint(ctx context.Context) (larkauth.Endpoint, error)
	TenantToken(ctx context.Context) (string, int64, error)
	BotInfo(ctx context.Context) (larkauth.BotInfo, error)
}

// Host is the channel protocol side of the hub (*ext.Hub).
type Host interface {
	ChannelReceive(ctx context.Context, contribution string, message wire.ChannelMessage) error
	ChannelPress(ctx context.Context, p wire.ChannelPressParams) (wire.ChannelPressResult, error)
}

// config configures one bot connection for one app. It stays unexported: the future program assembly passes
// the app identity and host seams through New and the options below.
type config struct {
	appID        string
	domain       string
	contribution string

	platform Platform
	host     Host
	identity func(context.Context, string) (policy, error)

	now            func() time.Time
	wait           func(ctx context.Context, d time.Duration) error
	receiveTimeout time.Duration
	pressTimeout   time.Duration
	// cardReadTimeout bounds the receipt lookup that rebuilds an over card.
	cardReadTimeout time.Duration
	pingInterval    time.Duration
	logf            func(format string, args ...any)

	httpClient *http.Client
	records    recordsClient
	renderCard func(text string, ask *wire.ChannelAsk) (string, error)
	lang       string
}

// Option adjusts a connection for the future assembly and tests.
type Option func(*config)

// WithDomain sets the API origin used to validate the long-connection endpoint.
func WithDomain(domain string) Option {
	return func(c *config) { c.domain = domain }
}

// WithReceiveTimeout bounds one host receive call; the platform waits about three seconds for the ack.
func WithReceiveTimeout(d time.Duration) Option {
	return func(c *config) { c.receiveTimeout = d }
}

// WithPingInterval overrides the platform ping interval (tests).
func WithPingInterval(d time.Duration) Option {
	return func(c *config) { c.pingInterval = d }
}

// WithWait replaces the reconnect sleep (tests).
func WithWait(wait func(context.Context, time.Duration) error) Option {
	return func(c *config) { c.wait = wait }
}

// WithClock replaces the clock (tests).
func WithClock(now func() time.Time) Option {
	return func(c *config) { c.now = now }
}

// WithLogf replaces diagnostics logging.
func WithLogf(logf func(format string, args ...any)) Option {
	return func(c *config) { c.logf = logf }
}

// WithPressTimeout bounds one channel.press host call so a stuck host cannot block later events.
func WithPressTimeout(d time.Duration) Option {
	return func(c *config) { c.pressTimeout = d }
}

// WithLanguage sets the language of plugin-generated toasts.
func WithLanguage(lang string) Option {
	return func(c *config) { c.lang = lang }
}

// Service owns the bot connection and the host receive calls.
type Service struct {
	cfg   config
	conn  *connection
	botID string

	sendMu   sync.Mutex
	inflight map[string]*sendCall

	confirmMu sync.Mutex
	confirm   map[string]struct{}
}

type sendCall struct {
	done   chan struct{}
	result wire.ChannelSendResult
	err    error
}

// New builds the bot service for one app and its host seams.
func New(ctx context.Context, appID, contribution string, platform Platform, host Host, opts ...Option) (*Service, error) {
	cfg := config{
		appID:        appID,
		domain:       "https://open.feishu.cn",
		contribution: contribution,
		platform:     platform,
		host:         host,
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	s := newService(cfg)
	initial, err := s.policy(ctx)
	if err != nil {
		return nil, err
	}
	s.cfg.identity = func(ctx context.Context, card string) (policy, error) {
		current, err := s.policy(ctx)
		if err == nil && current.Generation != initial.Generation {
			err = errPolicy
		}
		if err != nil || card == "" || current.Owner == "" {
			return current, err
		}
		key, err := s.receiptForMessage(ctx, card)
		if err != nil || key == "" {
			return policy{}, err
		}
		doc, _, found, err := s.loadReceipt(ctx, key)
		if err != nil || !found || doc.Generation != current.Generation || doc.Pair != current.Pair || doc.CardText == "" || doc.MessageID != card {
			return policy{}, err
		}
		return current, nil
	}
	return s, nil
}

func newService(cfg config) *Service {
	if cfg.receiveTimeout <= 0 {
		cfg.receiveTimeout = 2 * time.Second
	}
	// The host answers "processing" at about 2s and Feishu's card callback window is about 3s
	// (docs/extensions/channels.md); wait long enough for the processing answer without racing it.
	if cfg.pressTimeout <= 0 {
		cfg.pressTimeout = 2500 * time.Millisecond
	}
	// The callback answer window is about 3s; the host press can use most of
	// it, so the receipt read gets a short remaining budget.
	if cfg.cardReadTimeout <= 0 {
		cfg.cardReadTimeout = 500 * time.Millisecond
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	if cfg.wait == nil {
		cfg.wait = waitTimer
	}
	if cfg.logf == nil {
		cfg.logf = log.Printf
	}
	if cfg.httpClient == nil {
		cfg.httpClient = http.DefaultClient
	}
	if cfg.renderCard == nil {
		cfg.renderCard = renderCard
	}
	if cfg.records == nil {
		if rc, ok := cfg.host.(recordsClient); ok {
			cfg.records = rc
		}
	}
	s := &Service{cfg: cfg, inflight: map[string]*sendCall{}, confirm: map[string]struct{}{}}
	s.conn = newConnection(cfg, s.handlePayload)
	return s
}

// Run connects until ctx ends, reconnecting through the connection loop.
func (s *Service) Run(ctx context.Context) error {
	backoff := minBackoff
	for ctx.Err() == nil {
		id, err := s.botOpenID(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			s.cfg.logf("lark bot: identity: %v", err)
			if waitErr := s.cfg.wait(ctx, backoff); waitErr != nil {
				return nil
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}
		s.botID = id
		return s.conn.Run(ctx)
	}
	return nil
}

func (s *Service) botOpenID(ctx context.Context) (string, error) {
	if s.botID != "" {
		return s.botID, nil
	}
	info, err := s.cfg.platform.BotInfo(ctx)
	if err != nil {
		return "", err
	}
	return info.OpenID, nil
}

func waitTimer(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
