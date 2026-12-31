package feishubot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"github.com/nwverse/persona/server/internal/botcard"
)

// The long connection (Open Platform "Receive events through a persistent connection"): the app asks for a WebSocket address with its id and secret, and
// events and card callbacks arrive on it as protobuf frames. The hub needs no public address; Feishu keeps the
// connection's events for the app, so one lost while reconnecting is delivered again (by event id: handlers dedupe).
//
// Protocol (as the official SDKs speak it):
//   - POST <domain>/callback/ws/endpoint {"AppID","AppSecret"} → {code, msg, data: {URL, ClientConfig}}; the URL's
//     query names the connection (device_id) and the service id pings carry.
//   - The client pings every ClientConfig.PingInterval seconds (a control frame, header type=ping); the pong may carry
//     a new ClientConfig.
//   - A data frame's headers say its type (event / card), message id and, for a message split in parts, sum and seq.
//     The client answers each with the same frame, the payload replaced by {"code":200,"data":<base64 JSON>}; a card
//     callback's data is the toast / card to show at once. Feishu waits about 3 s for it and then retries.

// eventTurnWait is how long an event waits for the one before it: the handler returns quickly, so only a stuck one
// is waited for that long.
const eventTurnWait = 3 * time.Second

type clientConfig struct {
	ReconnectCount    int `json:"ReconnectCount,omitempty"`
	ReconnectInterval int `json:"ReconnectInterval,omitempty"`
	ReconnectNonce    int `json:"ReconnectNonce,omitempty"`
	PingInterval      int `json:"PingInterval,omitempty"`
}

const (
	defaultPing             = 2 * time.Minute
	minPingSec              = 10
	maxPingSec              = 600
	maxHandshakeHeaderBytes = 120
	pongGrace               = 5 * time.Second
	minBackoff              = 2 * time.Second
	maxBackoff              = time.Minute
	partsLifetime           = 10 * time.Second
	maxPartialAge           = 2 * time.Minute
	maxParts                = 1024
	maxCombinedBytes        = 16 << 20
	maxPartialTotalBytes    = 32 << 20
	maxPartialMessages      = 64
)

// Conn is one app's long connection.
type Conn struct {
	api     *Client
	handler Handler
	logf    func(string, ...any)

	mu                sync.Mutex
	state             ConnState
	ping              time.Duration
	reconnectInterval time.Duration
	reconnectNonce    time.Duration
	parts             map[string]*partial
	partialBytes      int                                  // retained message IDs and payload bytes
	now               func() time.Time                     // the current moment (time.Now; overridable in tests)
	pingAfter         func(time.Duration) <-chan time.Time // ping wait hook (nil uses time.NewTimer; overridable in tests)
	reconnectAfter    func(time.Duration) <-chan time.Time // reconnect/quota wait hook (nil uses time.NewTimer; overridable in tests)
	randInt64N        func(int64) int64                    // jitter RNG hook (nil uses rand.Int64N; overridable in tests)
}

type partial struct {
	bufs      [][]byte
	bytes     int // payload bytes; the global count also includes the message ID
	at        time.Time
	createdAt time.Time
}

func NewConn(api *Client, handler Handler, logf func(string, ...any)) *Conn {
	return &Conn{api: api, handler: handler, logf: logf, ping: defaultPing, parts: map[string]*partial{}, now: time.Now}
}

// State is the connection's state now.
func (c *Conn) State() ConnState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

func (c *Conn) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *Conn) jitterRand() func(int64) int64 {
	if c.randInt64N != nil {
		return c.randInt64N
	}
	return rand.Int64N
}

func (c *Conn) quotaRemaining() time.Duration {
	if c.api == nil {
		return 0
	}
	return c.api.quota().Remaining()
}

func (c *Conn) waitDelay(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	var tick <-chan time.Time
	var timer *time.Timer
	if c.reconnectAfter != nil {
		tick = c.reconnectAfter(d)
	} else {
		timer = time.NewTimer(d)
		defer timer.Stop()
		tick = timer.C
	}
	select {
	case <-ctx.Done():
		return false
	case <-tick:
		return true
	}
}

func (c *Conn) recordDisconnect(err error, lastErr *string, wait time.Duration) {
	msg := err.Error()
	c.mu.Lock()
	c.state.Connected, c.state.Since, c.state.Error = false, c.clock(), msg
	c.mu.Unlock()
	if msg != *lastErr {
		if c.logf != nil {
			c.logf("feishu bot: %v; reconnecting in %s", err, wait.Round(time.Second))
		}
		*lastErr = msg
	}
}

func (c *Conn) nextReconnectWait(backoff, retryAfter time.Duration, err error) time.Duration {
	if rem := c.quotaRemaining(); rem > 0 {
		return rem
	}
	c.mu.Lock()
	interval, nonce := c.reconnectInterval, c.reconnectNonce
	c.mu.Unlock()
	return botcodec.WSReconnectDelay(backoff, interval, nonce, retryAfter, tokenSourceErrorCode(err), c.jitterRand())
}

// Run keeps the connection up until ctx ends, reconnecting with backoff; the same failure is logged once.
func (c *Conn) Run(ctx context.Context) {
	backoff := minBackoff
	lastErr := ""
	for ctx.Err() == nil {
		if c.api != nil {
			if _, err := c.api.quota().Allow(); err != nil {
				if wait := c.api.quota().Remaining(); wait > 0 {
					c.recordDisconnect(err, &lastErr, wait)
					if !c.waitDelay(ctx, wait) {
						return
					}
					continue
				}
			}
		}
		start := c.clock()
		retryAfter, err := c.onceWithWait(ctx)
		if ctx.Err() != nil {
			return
		}
		if c.clock().Sub(start) > time.Minute {
			backoff = minBackoff
		}
		wait := c.nextReconnectWait(backoff, retryAfter, err)
		c.recordDisconnect(err, &lastErr, wait)
		if !c.waitDelay(ctx, wait) {
			return
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// endpoint asks for the connection's address.
func (c *Conn) endpoint(ctx context.Context) (string, *clientConfig, bool, error) {
	raw, cfg, official, _, err := c.endpointWithWait(ctx)
	return raw, cfg, official, err
}

func (c *Conn) endpointWithWait(ctx context.Context) (string, *clientConfig, bool, time.Duration, error) {
	gen, err := c.api.quota().Allow()
	if err != nil {
		return "", nil, false, 0, err
	}
	if c.api.tokens != nil {
		raw, cfg, official, err := c.tokenSourceEndpoint(ctx)
		if err != nil {
			if tokenSourceErrorCode(err) == botcodec.CodeMonthlyQuotaExceeded {
				c.api.recordQuotaRefusal()
				return "", nil, false, 0, err
			}
			return "", nil, false, tokenSourceRetryAfter(err), err
		}
		c.api.quota().RecordSuccess(gen)
		return raw, cfg, official, 0, nil
	}
	body, _ := json.Marshal(map[string]string{"AppID": c.api.appID, "AppSecret": c.api.appSecret})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.api.domain+"/callback/ws/endpoint", bytes.NewReader(body))
	if err != nil {
		return "", nil, false, 0, cleanErrorCause(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("locale", "zh")
	resp, err := c.api.http.Do(req)
	if err != nil {
		return "", nil, false, 0, cleanErrorCause(err)
	}
	defer resp.Body.Close()
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data *struct {
			URL          string        `json:"URL"`
			ClientConfig *clientConfig `json:"ClientConfig"`
		} `json:"data"`
	}
	if err := decodeBoundedJSON(resp.Body, controlResponseLimit, &out); err != nil {
		return "", nil, false, botcodec.RetryWait(resp.Header, resp.StatusCode, 0, 0),
			fmt.Errorf("endpoint: HTTP %d: %w", resp.StatusCode, err)
	}
	if out.Code == botcodec.CodeMonthlyQuotaExceeded {
		c.api.recordQuotaRefusal()
		return "", nil, false, 0, &APIError{Code: out.Code, Msg: out.Msg, Op: "endpoint"}
	}
	if resp.StatusCode == http.StatusTooManyRequests || out.Code != 0 || out.Data == nil || out.Data.URL == "" {
		var err error
		if out.Code != 0 || out.Msg != "" {
			err = &APIError{Code: out.Code, Msg: out.Msg, Op: "endpoint"}
		} else if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			err = fmt.Errorf("endpoint: HTTP %d", resp.StatusCode)
		} else {
			err = &APIError{Code: out.Code, Msg: out.Msg, Op: "endpoint"}
		}
		return "", nil, false, botcodec.RetryWait(resp.Header, resp.StatusCode, out.Code, 0), err
	}
	c.api.quota().RecordSuccess(gen)
	// A redirect can change the endpoint that supplied the address. Require the final response from the
	// original official endpoint, with a verified TLS peer.
	official := (c.api.domain == DomainFeishu || c.api.domain == DomainLark) &&
		resp.Request.URL.String() == req.URL.String() && verifiedTLS(resp)
	return out.Data.URL, out.Data.ClientConfig, official, 0, nil
}

// tokenSourceEndpoint is the address the app's token source gives (NewWithTokens). It counts as the official endpoint's
// only on the two clouds and only for a host of the app's own cloud (feishu.cn or larksuite.com, or a name under it):
// the dial itself still has to be wss with a verified TLS peer on that host before callbacks are marked official. A
// private deployment's, or another host's, never is.
func (c *Conn) tokenSourceEndpoint(ctx context.Context) (string, *clientConfig, bool, error) {
	var ep botcard.EndpointConfig
	var err error
	if src, ok := c.api.tokens.(botcard.EndpointConfigSource); ok {
		ep, err = src.EndpointConfig(ctx)
	} else {
		raw, ping, e := c.api.tokens.Endpoint(ctx)
		ep, err = botcard.NewEndpointConfig(raw, ping, 0, 0, 0), e
	}
	if err != nil {
		return "", nil, false, err
	}
	raw := ep.URL()
	if raw == "" {
		return "", nil, false, &APIError{Op: "endpoint", Msg: "the token source answered no address"}
	}
	var cfg *clientConfig
	pingSec := 0
	if ping := ep.Ping(); ping > 0 {
		pingSec = int(min(ping/time.Second, time.Duration(math.MaxInt)))
	}
	rc, ri, rn := ep.ReconnectCount(), ep.ReconnectInterval(), ep.ReconnectNonce()
	if pingSec > 0 || rc != 0 || ri != 0 || rn != 0 {
		cfg = &clientConfig{
			PingInterval:      pingSec,
			ReconnectCount:    rc,
			ReconnectInterval: ri,
			ReconnectNonce:    rn,
		}
	}
	return raw, cfg, cloudHost(c.api.domain, raw), nil
}

func tokenSourceErrorCode(err error) int {
	if err == nil {
		return 0
	}
	var coded interface{ PlatformErrorCode() int }
	if errors.As(err, &coded) {
		if code := coded.PlatformErrorCode(); code != 0 {
			return code
		}
	}
	var legacy interface{ FeishuCode() int }
	if errors.As(err, &legacy) {
		if code := legacy.FeishuCode(); code != 0 {
			return code
		}
	}
	return errorCode(err)
}

func tokenSourceRetryAfter(err error) time.Duration {
	if err == nil {
		return 0
	}
	var timed interface{ RetryAfterDuration() time.Duration }
	if errors.As(err, &timed) {
		if d := timed.RetryAfterDuration(); d > 0 {
			return d
		}
	}
	return 0
}

// cloudHost says whether raw's host is the cloud of domain's: feishu.cn for Feishu's open platform, larksuite.com for
// Lark's, or a name under it. Any other domain (a private deployment) has none.
func cloudHost(domain, raw string) bool {
	cloud := platformCloud(domain)
	if cloud == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == cloud || strings.HasSuffix(host, "."+cloud)
}

// platformCloud is the cloud's own domain of one of the two open platforms, read from its constant (DomainFeishu,
// DomainLark): the platform's host without its "open." label. "" for any other domain.
func platformCloud(domain string) string {
	if domain != DomainFeishu && domain != DomainLark {
		return ""
	}
	u, err := url.Parse(domain)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "open.")
}

func verifiedTLS(resp *http.Response) bool {
	return resp.TLS != nil && len(resp.TLS.VerifiedChains) != 0
}

// clampPingInterval validates and bounds a server-supplied ping interval in whole seconds
// before multiplying by time.Second so oversized values cannot overflow int64 duration arithmetic
// and tiny values cannot trigger a ping storm.
func clampPingInterval(sec int) (time.Duration, bool) {
	if sec <= 0 {
		return 0, false
	}
	if sec < minPingSec {
		sec = minPingSec
	} else if sec > maxPingSec {
		sec = maxPingSec
	}
	return time.Duration(sec) * time.Second, true
}

func (c *Conn) configure(cfg *clientConfig) bool {
	if cfg == nil {
		return false
	}
	ping, pingOK := clampPingInterval(cfg.PingInterval)
	reconnectInterval, reconnectNonce := botcodec.ClampWSReconnectPolicy(cfg.ReconnectInterval, cfg.ReconnectNonce)
	if !pingOK && reconnectInterval == 0 && reconnectNonce == 0 {
		return false
	}
	c.mu.Lock()
	pingChanged := false
	if pingOK && c.ping != ping {
		c.ping = ping
		pingChanged = true
	}
	if reconnectInterval > 0 {
		c.reconnectInterval = reconnectInterval
		c.reconnectNonce = reconnectNonce
	} else if reconnectNonce > 0 {
		c.reconnectNonce = reconnectNonce
	}
	c.mu.Unlock()
	return pingChanged
}

func (c *Conn) reconnectPolicy() (interval, nonce time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reconnectInterval, c.reconnectNonce
}

func (c *Conn) pingEvery() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ping
}

// once runs one connection until it fails.
func (c *Conn) once(ctx context.Context) error {
	_, err := c.onceWithWait(ctx)
	return err
}

func (c *Conn) onceWithWait(ctx context.Context) (time.Duration, error) {
	ectx, cancel := context.WithTimeout(ctx, 15*time.Second)
	raw, cfg, official, retryAfter, err := c.endpointWithWait(ectx)
	cancel()
	if err != nil {
		return retryAfter, err
	}
	c.configure(cfg)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "wss" && u.Scheme != "ws") {
		return 0, fmt.Errorf("endpoint: bad address")
	}
	service, _ := strconv.ParseInt(u.Query().Get("service_id"), 10, 32)

	dctx, dcancel := context.WithTimeout(ctx, 15*time.Second)
	ws, resp, err := websocket.Dial(dctx, raw, &websocket.DialOptions{HTTPClient: c.api.http})
	dcancel()
	if err != nil {
		var wait time.Duration
		if resp != nil {
			wait = botcodec.RetryWait(resp.Header, resp.StatusCode, 0, 0)
		}
		return wait, sanitizeDialError(err, resp)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(16 << 20)
	isOfficial := official && u.Scheme == "wss" && verifiedTLS(resp) && resp.Request.URL.Host == u.Host
	return 0, c.serveConn(ctx, ws, int32(service), isOfficial)
}

type wsTransport interface {
	Read(context.Context) (websocket.MessageType, []byte, error)
	Write(context.Context, websocket.MessageType, []byte) error
	CloseNow() error
}

func (c *Conn) serveConn(ctx context.Context, ws wsTransport, service int32, official bool) error {
	c.mu.Lock()
	clear(c.parts) // a partial from a previous connection cannot inherit this connection's proof
	c.partialBytes = 0
	c.state.Connected, c.state.Since, c.state.Error = true, c.clock(), ""
	c.mu.Unlock()
	if c.logf != nil {
		c.logf("feishu bot: connected")
	}

	cctx, stop := context.WithCancel(ctx)
	if official {
		cctx = botcard.WithOfficialConnection(cctx)
	}
	pingChanged := make(chan struct{}, 1)
	notifyPingChanged := func() {
		select {
		case pingChanged <- struct{}{}:
		default:
		}
	}
	var wmu sync.Mutex
	write := func(f *Frame) error {
		wmu.Lock()
		defer wmu.Unlock()
		wctx, cancel := context.WithTimeout(cctx, 10*time.Second)
		defer cancel()
		return ws.Write(wctx, websocket.MessageBinary, f.Marshal())
	}
	var pingWG sync.WaitGroup
	pingWG.Add(1)
	go func() {
		defer pingWG.Done()
		for {
			ping := &Frame{Service: service, Method: frameControl, Headers: []Header{{Key: "type", Value: "ping"}}}
			if err := write(ping); err != nil {
				stop()
				return
			}
			// A split message whose rest never arrives leaves a partial (up to the read limit in
			// size); piggyback the sweep on the ping so it is reaped even with no more data frames.
			c.sweepParts()
			if !waitNextPing(cctx, time.Time{}, c.clock, c.pingEvery, c.pingAfter, pingChanged) {
				return
			}
		}
	}()
	defer func() {
		stop()
		_ = ws.CloseNow()
		pingWG.Wait()
	}()
	var lastEvent chan struct{} // closed once the last event frame read is handled
	for {
		// A peer gone without closing (sleep, NAT, network change) would leave Read waiting forever: Feishu answers
		// every ping, so silence longer than two of them means the connection is dead.
		rctx, cancel := context.WithTimeout(cctx, 2*c.pingEvery()+pongGrace)
		typ, data, err := ws.Read(rctx)
		cancel()
		if err != nil {
			if cctx.Err() != nil && ctx.Err() == nil {
				return errors.New("ping failed")
			}
			return fmt.Errorf("read: %w", err)
		}
		if typ != websocket.MessageBinary {
			continue
		}
		f, err := UnmarshalFrame(data)
		if err != nil {
			continue
		}
		switch f.Method {
		case frameControl:
			if f.Header("type") == "pong" && len(f.Payload) > 0 {
				var cfg clientConfig
				if json.Unmarshal(f.Payload, &cfg) == nil {
					if c.configure(&cfg) {
						notifyPingChanged()
					}
				}
			}
		case frameData:
			if f.Header("type") != "event" {
				go c.data(cctx, f, write) // a card press: answered at once, not behind the events
				continue
			}
			// Events are handled in the order they came: each in its own goroutine, one sent right after another
			// could reach the handler first (two messages to the bot taken the wrong way round). One stuck in the
			// handler holds the next for eventTurnWait at most.
			prev, done := lastEvent, make(chan struct{})
			lastEvent = done
			go func() {
				defer close(done)
				if prev != nil {
					t := time.NewTimer(eventTurnWait)
					select {
					case <-prev:
					case <-t.C:
					case <-cctx.Done():
						t.Stop()
						return
					}
					t.Stop()
				}
				if cctx.Err() != nil {
					return
				}
				c.data(cctx, f, write)
			}()
		}
	}
}

func nextPingWait(sentAt, now time.Time, interval time.Duration) time.Duration {
	if interval <= 0 {
		return 0
	}
	elapsed := now.Sub(sentAt)
	if elapsed < 0 {
		return interval
	}
	if elapsed >= interval {
		return 0
	}
	return interval - elapsed
}

func waitNextPing(
	ctx context.Context,
	sentAt time.Time,
	now func() time.Time,
	interval func() time.Duration,
	after func(time.Duration) <-chan time.Time,
	changed <-chan struct{},
) bool {
	if ctx.Err() != nil {
		return false
	}
	if now == nil {
		now = time.Now
	}
	curInterval := interval()
	var remain time.Duration
	if sentAt.IsZero() {
		sentAt = now()
		remain = nextPingWait(sentAt, sentAt, curInterval)
	} else {
		remain = nextPingWait(sentAt, now(), curInterval)
	}
	if remain <= 0 {
		return ctx.Err() == nil
	}
	var tick <-chan time.Time
	var timer *time.Timer
	if after != nil {
		tick = after(remain)
	} else {
		timer = time.NewTimer(remain)
		defer timer.Stop()
		tick = timer.C
	}
	for {
		select {
		case <-ctx.Done():
			return false
		case <-tick:
			return ctx.Err() == nil
		case <-changed:
			newInterval := interval()
			if newInterval == curInterval {
				continue
			}
			curInterval = newInterval
			remain = nextPingWait(sentAt, now(), curInterval)
			if remain <= 0 {
				return ctx.Err() == nil
			}
			if after != nil {
				tick = after(remain)
			} else {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(remain)
			}
		}
	}
}

// data handles one data frame (or a part of one) and answers it.
func (c *Conn) data(ctx context.Context, f *Frame, write func(*Frame) error) {
	if ctx.Err() != nil {
		return
	}
	typ := f.Header("type")
	if typ != "event" && typ != "card" {
		return
	}
	payload := f.Payload
	if f.Header("sum") != "" {
		sum, ok := f.HeaderInt("sum")
		if !ok || sum < 1 {
			return
		}
		if sum > 1 {
			seq, ok := f.HeaderInt("seq")
			if !ok {
				return
			}
			if payload = c.combine(ctx, f.Header("message_id"), sum, seq, payload); payload == nil {
				return
			}
		}
	}
	if ctx.Err() != nil {
		return
	}
	c.mu.Lock()
	c.state.LastEvent = c.clock()
	c.mu.Unlock()
	start := time.Now()
	var res any
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("handler panicked: %v", r)
			}
		}()
		res, err = c.handler(ctx, payload)
	}()
	code := http.StatusOK
	var body []byte
	if err != nil {
		if c.logf != nil {
			c.logf("feishu bot: event: %v", err)
		}
		code = http.StatusInternalServerError
	} else if res != nil {
		body, _ = json.Marshal(res)
	}
	if ctx.Err() != nil {
		return
	}
	resp, _ := json.Marshal(struct {
		Code    int               `json:"code"`
		Headers map[string]string `json:"headers"`
		Data    []byte            `json:"data"`
	}{code, nil, body})
	out := *f
	out.Headers = append(append([]Header{}, f.Headers...), Header{Key: "biz_rt", Value: strconv.FormatInt(time.Since(start).Milliseconds(), 10)})
	out.Payload = resp
	if err := write(&out); err != nil && c.logf != nil {
		c.logf("feishu bot: answer an event: %v", err)
	}
}

// combine collects the parts of a split message; it returns the whole payload once every part is in.
// The idle clock restarts with every accepted part, so a slow link can cross partsLifetime. A hard
// absolute age and per-message / aggregate budgets keep retransmissions from retaining state forever.
func (c *Conn) combine(ctx context.Context, id string, sum, seq int, b []byte) []byte {
	now := c.clock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil || id == "" || sum < 2 || sum > maxParts || seq < 0 || seq >= sum {
		return nil
	}
	if c.parts == nil {
		c.parts = map[string]*partial{}
	}
	if p := c.parts[id]; p != nil && now.Sub(p.createdAt) > maxPartialAge {
		c.dropPartial(id)
		return nil
	}
	for k, q := range c.parts {
		if k != id && (now.Sub(q.at) > partsLifetime || now.Sub(q.createdAt) > maxPartialAge) {
			c.dropPartial(k)
		}
	}
	if b == nil {
		b = []byte{}
	}
	p := c.parts[id]
	messageBytes := len(b)
	if p != nil && len(p.bufs) == sum {
		messageBytes = p.bytes - len(p.bufs[seq]) + len(b)
	}
	totalBytes := c.partialBytes + messageBytes
	if p == nil {
		totalBytes += len(id)
	} else {
		totalBytes -= p.bytes
	}
	if messageBytes > maxCombinedBytes {
		c.dropPartial(id)
		return nil
	}
	if totalBytes > maxPartialTotalBytes || p == nil && len(c.parts) >= maxPartialMessages {
		return nil
	}
	if p == nil {
		p = &partial{bufs: make([][]byte, sum), createdAt: now}
		c.parts[id] = p
	} else if len(p.bufs) != sum {
		p.bufs = make([][]byte, sum)
	}
	p.at, p.bytes, p.bufs[seq] = now, messageBytes, b
	c.partialBytes = totalBytes
	for _, part := range p.bufs {
		if part == nil {
			return nil
		}
	}
	all := make([]byte, 0, p.bytes)
	for _, part := range p.bufs {
		all = append(all, part...)
	}
	c.dropPartial(id)
	return all
}

// dropPartial removes one entry and releases its exact share of the aggregate budget; c.mu is held.
func (c *Conn) dropPartial(id string) {
	if p := c.parts[id]; p != nil {
		c.partialBytes -= p.bytes + len(id)
		delete(c.parts, id)
	}
}

// sweepParts drops partials whose last part arrived more than partsLifetime ago or whose absolute
// age passed maxPartialAge. The ping tick calls it so abandoned partials are reaped with no data frames.
func (c *Conn) sweepParts() {
	now := c.clock()
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, p := range c.parts {
		if now.Sub(p.at) > partsLifetime || now.Sub(p.createdAt) > maxPartialAge {
			c.dropPartial(k)
		}
	}
}

// sanitizeDialError strips credentials, query parameters and fragments from any frontier URL
// embedded in a WebSocket dial failure or handshake response headers while preserving scheme://host/path,
// HTTP status codes, underlying transport errors and errors.Is semantics (such as context.Canceled).
func sanitizeDialError(err error, resp *http.Response) error {
	if err == nil {
		return nil
	}
	cleaned := cleanErrorCause(err)
	if resp != nil {
		if status := sanitizeHandshakeHeader(resp.Header.Get("Handshake-Status")); status != "" {
			detail := status
			if msg := sanitizeHandshakeHeader(resp.Header.Get("Handshake-Msg")); msg != "" {
				detail = truncateUTF8Bytes(status+" "+msg, maxHandshakeHeaderBytes)
			}
			if errors.Is(cleaned, context.Canceled) || errors.Is(cleaned, context.DeadlineExceeded) {
				return fmt.Errorf("handshake: %s: %w", detail, cleaned)
			}
			return fmt.Errorf("handshake: %s", detail)
		}
	}
	if resp != nil && resp.StatusCode > 0 {
		code := strconv.Itoa(resp.StatusCode)
		msg := cleaned.Error()
		if !strings.Contains(msg, "HTTP "+code) && !strings.Contains(msg, "got "+code) {
			return fmt.Errorf("dial: HTTP %d: %w", resp.StatusCode, cleaned)
		}
	}
	return fmt.Errorf("dial: %w", cleaned)
}

func cleanErrorCause(err error) error {
	if err == nil {
		return nil
	}
	if ue, ok := err.(*url.Error); ok {
		return &url.Error{
			Op:  sanitizeURLsInText(ue.Op),
			URL: sanitizeURL(ue.URL),
			Err: cleanErrorCause(ue.Err),
		}
	}
	if u, ok := err.(interface{ Unwrap() error }); ok {
		origInner := u.Unwrap()
		cleanInner := cleanErrorCause(origInner)
		rawMsg := err.Error()
		cleanMsg := sanitizeURLsInText(rawMsg)
		if cleanInner == origInner && cleanMsg == rawMsg {
			return err
		}
		if origInner != nil {
			if origInnerMsg := origInner.Error(); origInnerMsg != "" {
				if idx := strings.Index(rawMsg, origInnerMsg); idx >= 0 {
					prefix := sanitizeURLsInText(rawMsg[:idx])
					suffix := sanitizeURLsInText(rawMsg[idx+len(origInnerMsg):])
					return fmt.Errorf("%s%w%s", prefix, cleanInner, suffix)
				}
			}
		}
		if cleanInner != nil {
			return fmt.Errorf("%s: %w", cleanMsg, cleanInner)
		}
		return errors.New(cleanMsg)
	}
	if u, ok := err.(interface{ Unwrap() []error }); ok {
		origCauses := u.Unwrap()
		changed := false
		cleanCauses := make([]error, len(origCauses))
		for i, c := range origCauses {
			cleanCauses[i] = cleanErrorCause(c)
			if cleanCauses[i] != c {
				changed = true
			}
		}
		rawMsg := err.Error()
		cleanMsg := sanitizeURLsInText(rawMsg)
		if !changed && cleanMsg == rawMsg {
			return err
		}
		return errors.Join(cleanCauses...)
	}
	rawMsg := err.Error()
	cleanMsg := sanitizeURLsInText(rawMsg)
	if cleanMsg == rawMsg {
		return err
	}
	return errors.New(cleanMsg)
}

func sanitizeURL(raw string) string {
	if raw == "" {
		return ""
	}
	if u, err := url.Parse(raw); err == nil && u.Opaque == "" {
		clean := url.URL{
			Scheme:  u.Scheme,
			Host:    u.Host,
			Path:    u.Path,
			RawPath: u.RawPath,
		}
		return clean.String()
	}
	s := raw
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	if u, err := url.Parse(s); err == nil && u.Opaque == "" {
		clean := url.URL{
			Scheme:  u.Scheme,
			Host:    u.Host,
			Path:    u.Path,
			RawPath: u.RawPath,
		}
		return clean.String()
	}
	if idx := strings.Index(s, "://"); idx >= 0 {
		prefix := s[:idx+3]
		rest := s[idx+3:]
		authority, path := rest, ""
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			authority, path = rest[:slash], rest[slash:]
		}
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			authority = authority[at+1:]
		}
		return prefix + authority + path
	}
	return s
}

func matchURLScheme(s string) int {
	for _, prefix := range [...]string{"https://", "http://", "wss://", "ws://"} {
		if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
			return len(prefix)
		}
	}
	return 0
}

func isASCIIAlphaNum(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

func sanitizeURLsInText(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	var b strings.Builder
	wrote := false
	last := 0
	for i := 0; i < len(s); {
		if i > 0 && isASCIIAlphaNum(s[i-1]) {
			i++
			continue
		}
		schemeLen := matchURLScheme(s[i:])
		if schemeLen == 0 {
			i++
			continue
		}
		end := i + schemeLen
		for end < len(s) {
			r, size := utf8.DecodeRuneInString(s[end:])
			if r <= ' ' || unicode.IsSpace(r) || unicode.IsControl(r) ||
				r == '"' || r == '\'' || r == '<' || r == '>' || r == '`' {
				break
			}
			end += size
		}
		quoted := i > 0 && end < len(s) &&
			((s[i-1] == '"' && s[end] == '"') ||
				(s[i-1] == '\'' && s[end] == '\'') ||
				(s[i-1] == '<' && s[end] == '>') ||
				(s[i-1] == '`' && s[end] == '`'))
		rawEnd := end
		if !quoted {
		trimLoop:
			for rawEnd > i+schemeLen {
				switch s[rawEnd-1] {
				case '.', ',', ';', ':':
					rawEnd--
				case ')':
					if strings.Count(s[i:rawEnd], ")") > strings.Count(s[i:rawEnd], "(") {
						rawEnd--
					} else {
						break trimLoop
					}
				case ']':
					if strings.Count(s[i:rawEnd], "]") > strings.Count(s[i:rawEnd], "[") {
						rawEnd--
					} else {
						break trimLoop
					}
				default:
					break trimLoop
				}
			}
		}
		raw := s[i:rawEnd]
		clean := sanitizeURL(raw)
		if clean != raw {
			if !wrote {
				b.Grow(len(s))
				wrote = true
			}
			b.WriteString(s[last:i])
			b.WriteString(clean)
			last = rawEnd
		}
		i = rawEnd
	}
	if !wrote {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func sanitizeHandshakeHeader(v string) string {
	if v == "" {
		return ""
	}
	s := stripQueryTokens(sanitizeURLsInText(v))
	var b strings.Builder
	b.Grow(min(len(s), maxHandshakeHeaderBytes))
	pendingSpace := false
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' || unicode.IsSpace(r) {
			if b.Len() > 0 {
				pendingSpace = true
			}
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		if pendingSpace {
			b.WriteByte(' ')
			pendingSpace = false
		}
		b.WriteRune(r)
	}
	return truncateUTF8Bytes(b.String(), maxHandshakeHeaderBytes)
}

func stripQueryTokens(s string) string {
	if !strings.ContainsRune(s, '?') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '?' && i+1 < len(s) {
			next, _ := utf8.DecodeRuneInString(s[i+1:])
			if next > ' ' && !unicode.IsSpace(next) && !unicode.IsControl(next) &&
				next != '"' && next != '\'' && next != '<' && next != '>' && next != '`' {
				i++
				for i < len(s) {
					r, size := utf8.DecodeRuneInString(s[i:])
					if r <= ' ' || unicode.IsSpace(r) || unicode.IsControl(r) ||
						r == '"' || r == '\'' || r == '<' || r == '>' || r == '`' {
						break
					}
					i += size
				}
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		b.WriteRune(r)
		i += size
	}
	return b.String()
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
