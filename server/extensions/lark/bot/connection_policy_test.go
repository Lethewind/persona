package bot

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
	"pgregory.net/rapid"
)

type scriptedPlatform struct {
	mu       sync.Mutex
	calls    int
	endpoint func(call int) (larkauth.Endpoint, error)
}

func (p *scriptedPlatform) Endpoint(context.Context) (larkauth.Endpoint, error) {
	p.mu.Lock()
	p.calls++
	call := p.calls
	fn := p.endpoint
	p.mu.Unlock()
	return fn(call)
}

func (p *scriptedPlatform) TenantToken(context.Context) (string, int64, error) {
	return "tok", 3600, nil
}

func (p *scriptedPlatform) BotInfo(context.Context) (larkauth.BotInfo, error) {
	return larkauth.BotInfo{OpenID: testBotOpenID, AppName: "Test Bot"}, nil
}

func (p *scriptedPlatform) endpointCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

type onePongThenFailTransport struct {
	mu   sync.Mutex
	sent bool
	pong []byte
	err  error
}

func (f *onePongThenFailTransport) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.sent {
		f.sent = true
		return websocket.MessageBinary, append([]byte(nil), f.pong...), nil
	}
	if ctx.Err() != nil {
		return 0, nil, ctx.Err()
	}
	return 0, nil, f.err
}

func (f *onePongThenFailTransport) Write(context.Context, websocket.MessageType, []byte) error {
	return nil
}

func TestSanitizeDialErrorStripsNestedURLErrorSecrets(t *testing.T) {
	outerURL := "wss://user_a:pass_a@msg-frontier.feishu.cn/ws/v2?ticket=secret_ticket_1&device_id=dev_secret_1&service_id=42#frag_1"
	innerURL := "https://user_b:pass_b@msg-frontier.feishu.cn/ws/v2?ticket=secret_ticket_2&access_key=ak_secret_2#frag_2"

	nested := fmt.Errorf("failed to WebSocket dial: %w", &url.Error{
		Op:  "Get",
		URL: outerURL,
		Err: &url.Error{
			Op:  "dial",
			URL: innerURL,
			Err: context.DeadlineExceeded,
		},
	})
	resp := &http.Response{StatusCode: http.StatusForbidden}

	got := sanitizeDialError(nested, resp)
	if got == nil {
		t.Fatal("sanitizeDialError returned nil")
	}
	msg := got.Error()
	for _, secret := range []string{
		"user_a", "pass_a", "secret_ticket_1", "dev_secret_1", "service_id=42", "frag_1",
		"user_b", "pass_b", "secret_ticket_2", "ak_secret_2", "frag_2", "?", "#",
	} {
		if strings.Contains(msg, secret) {
			t.Fatalf("sanitized dial error %q leaked %q", msg, secret)
		}
	}
	if !strings.Contains(msg, "wss://msg-frontier.feishu.cn/ws/v2") {
		t.Fatalf("sanitized dial error %q lost outer scheme/host/path", msg)
	}
	if !strings.Contains(msg, "https://msg-frontier.feishu.cn/ws/v2") {
		t.Fatalf("sanitized dial error %q lost inner scheme/host/path", msg)
	}
	if !strings.Contains(msg, "HTTP 403") {
		t.Fatalf("sanitized dial error %q lost HTTP status code", msg)
	}
	if !errors.Is(got, context.DeadlineExceeded) {
		t.Fatalf("sanitized dial error %q lost errors.Is(context.DeadlineExceeded)", msg)
	}
	var ue *url.Error
	if !errors.As(got, &ue) {
		t.Fatalf("sanitized dial error %q lost *url.Error unwrap chain", msg)
	}
	if ue.URL != "wss://msg-frontier.feishu.cn/ws/v2" {
		t.Fatalf("unwrapped outer url.Error.URL = %q", ue.URL)
	}
	var innerUE *url.Error
	if !errors.As(ue.Err, &innerUE) {
		t.Fatalf("unwrapped inner error %v is not *url.Error", ue.Err)
	}
	if innerUE.URL != "https://msg-frontier.feishu.cn/ws/v2" {
		t.Fatalf("unwrapped inner url.Error.URL = %q", innerUE.URL)
	}
}

func TestConnectionRunSanitizesDialLogs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Handshake-Status", "403")
		w.Header().Set("Handshake-Msg", "rejected wss://u:p@frontier.example/ws?ticket=hdr_secret_99\r\ninjected")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?service_id=42&ticket=dial_secret_abc&device_id=dev_xyz#frag"
	plat := &scriptedPlatform{
		endpoint: func(int) (larkauth.Endpoint, error) {
			return larkauth.Endpoint{URL: wsURL}, nil
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		mu   sync.Mutex
		logs []string
	)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c := newConnection(config{
		appID:    testAppID,
		domain:   srv.URL,
		platform: plat,
		now:      func() time.Time { return now },
		wait: func(context.Context, time.Duration) error {
			cancel()
			return context.Canceled
		},
		logf: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
	}, func(context.Context, []byte) ([]byte, error) { return nil, nil })

	if err := c.Run(ctx); err != nil {
		t.Fatalf("Run returned %v, want nil on cancel", err)
	}

	mu.Lock()
	joined := strings.Join(logs, "\n")
	mu.Unlock()
	if joined == "" {
		t.Fatal("expected disconnect log entry")
	}
	for _, secret := range []string{"dial_secret_abc", "dev_xyz", "hdr_secret_99", "ticket=", "device_id=", "u:p", "\r"} {
		if strings.Contains(joined, secret) {
			t.Fatalf("connection log %q leaked %q", joined, secret)
		}
	}
	if !strings.Contains(joined, "handshake: 403") {
		t.Fatalf("connection log %q missing sanitized handshake status", joined)
	}
}

func TestConnectionQuotaPauseLadderAndReset(t *testing.T) {
	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Calls 1..5 fail with 99991403 (ladder: 1h, 2h, 4h, 6h, 6h cap).
	// Call 6 succeeds and resets the quota ladder; call 7 fails again with 99991403 -> back to 1h.
	plat := &scriptedPlatform{
		endpoint: func(call int) (larkauth.Endpoint, error) {
			if call == 6 {
				return larkauth.Endpoint{URL: "wss://open.feishu.cn/ws?service_id=7"}, nil
			}
			return larkauth.Endpoint{}, &larkauth.Error{
				Kind: "other",
				Op:   "endpoint",
				Code: botcodec.CodeMonthlyQuotaExceeded,
				Msg:  "monthly quota exceeded",
			}
		},
	}

	var waits []time.Duration
	c := newConnection(config{
		appID:    testAppID,
		domain:   "https://open.feishu.cn",
		platform: plat,
		now:      getNow,
		wait: func(_ context.Context, d time.Duration) error {
			waits = append(waits, d)
			// Wake early on the first pause to confirm Run re-checks QuotaPause without calling Endpoint.
			if len(waits) == 1 {
				advance(30 * time.Minute)
				return nil
			}
			advance(d)
			if len(waits) >= 8 {
				cancel()
				return context.Canceled
			}
			return nil
		},
		logf: func(string, ...any) {},
	}, func(context.Context, []byte) ([]byte, error) { return nil, nil })
	c.randInt64N = func(int64) int64 { return 0 }
	c.dial = func(context.Context, string) (wsTransport, func(), *http.Response, error) {
		return nil, nil, nil, errors.New("dial closed")
	}

	if err := c.Run(ctx); err != nil {
		t.Fatalf("Run returned %v", err)
	}

	want := []time.Duration{
		time.Hour,
		30 * time.Minute,
		2 * time.Hour,
		4 * time.Hour,
		6 * time.Hour,
		6 * time.Hour,
		maxBackoff,
		time.Hour,
	}
	if len(waits) != len(want) {
		t.Fatalf("waits = %v, want %v", waits, want)
	}
	for i := range want {
		if waits[i] != want[i] {
			t.Fatalf("waits[%d] = %v, want %v (all=%v)", i, waits[i], want[i], waits)
		}
	}
	if got := plat.endpointCalls(); got != 7 {
		t.Fatalf("endpoint calls = %d, want 7 (must not probe while quota pause is active)", got)
	}
}

func TestConnectionAppliesInitialAndPongReconnectPolicy(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	plat := &scriptedPlatform{
		endpoint: func(int) (larkauth.Endpoint, error) {
			var ep larkauth.Endpoint
			ep.URL = "wss://open.feishu.cn/ws?service_id=42"
			ep.ClientConfig.PingInterval = 60
			ep.ClientConfig.ReconnectInterval = 90
			ep.ClientConfig.ReconnectNonce = 15
			return ep, nil
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var waits []time.Duration
	c := newConnection(config{
		appID:    testAppID,
		domain:   "https://open.feishu.cn",
		platform: plat,
		now:      func() time.Time { return now },
		wait: func(_ context.Context, d time.Duration) error {
			waits = append(waits, d)
			cancel()
			return context.Canceled
		},
		logf: func(string, ...any) {},
	}, func(context.Context, []byte) ([]byte, error) { return nil, nil })
	c.randInt64N = func(n int64) int64 { return n - 1 }

	pong := &botcodec.Frame{
		Service: 42,
		Method:  botcodec.FrameControl,
		Headers: []botcodec.Header{{Key: "type", Value: "pong"}},
		Payload: []byte(`{"PingInterval":45,"ReconnectInterval":120,"ReconnectNonce":20}`),
	}
	c.dial = func(context.Context, string) (wsTransport, func(), *http.Response, error) {
		return &onePongThenFailTransport{pong: pong.Marshal(), err: errors.New("eof")}, func() {}, nil, nil
	}

	if err := c.Run(ctx); err != nil {
		t.Fatalf("Run returned %v", err)
	}

	gotInterval, gotNonce := c.reconnectPolicy()
	if gotInterval != 120*time.Second || gotNonce != 20*time.Second {
		t.Fatalf("reconnectPolicy = (%v, %v), want (120s, 20s)", gotInterval, gotNonce)
	}
	if len(waits) != 1 {
		t.Fatalf("waits = %v, want 1", waits)
	}
	wantWait := 120*time.Second + 20*time.Second - time.Nanosecond
	if waits[0] != wantWait {
		t.Fatalf("wait = %v, want %v", waits[0], wantWait)
	}

	// Verify initial endpoint policy is applied even when dialing fails before serveConn runs.
	c2 := newConnection(config{
		appID:    testAppID,
		domain:   "https://open.feishu.cn",
		platform: plat,
		now:      func() time.Time { return now },
		logf:     func(string, ...any) {},
	}, nil)
	c2.randInt64N = func(int64) int64 { return 0 }
	c2.dial = func(context.Context, string) (wsTransport, func(), *http.Response, error) {
		return nil, nil, nil, errors.New("connection refused")
	}
	if err := c2.runOnce(context.Background()); err == nil {
		t.Fatal("expected dial error")
	}
	initInterval, initNonce := c2.reconnectPolicy()
	if initInterval != 90*time.Second || initNonce != 15*time.Second {
		t.Fatalf("initial reconnectPolicy = (%v, %v), want (90s, 15s)", initInterval, initNonce)
	}
	if got := c2.reconnectWait(errors.New("dial failed"), minBackoff); got != 90*time.Second {
		t.Fatalf("reconnectWait after initial endpoint policy = %v, want 90s", got)
	}
}

func TestConnectionAuthRejectionCooldown(t *testing.T) {
	authCodes := []int{1000040345, 10003, 10014, 99991660, 99991665}
	for _, code := range authCodes {
		t.Run(fmt.Sprintf("code_%d", code), func(t *testing.T) {
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			plat := &scriptedPlatform{
				endpoint: func(int) (larkauth.Endpoint, error) {
					return larkauth.Endpoint{}, &larkauth.Error{
						Kind: larkauth.ErrKindAuth,
						Op:   "endpoint",
						Code: code,
						Msg:  "auth rejected",
					}
				},
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			var gotWait time.Duration
			c := newConnection(config{
				appID:    testAppID,
				domain:   "https://open.feishu.cn",
				platform: plat,
				now:      func() time.Time { return now },
				wait: func(_ context.Context, d time.Duration) error {
					gotWait = d
					cancel()
					return context.Canceled
				},
				logf: func(string, ...any) {},
			}, nil)
			c.randInt64N = func(int64) int64 { return 0 }

			if err := c.Run(ctx); err != nil {
				t.Fatalf("Run returned %v", err)
			}
			if gotWait < botcodec.WSAuthRejectionCooldown {
				t.Fatalf("code %d wait = %v, want >= %v", code, gotWait, botcodec.WSAuthRejectionCooldown)
			}
			if gotWait > botcodec.WSMaxReconnectDelay {
				t.Fatalf("code %d wait = %v, want <= %v", code, gotWait, botcodec.WSMaxReconnectDelay)
			}
		})
	}
}

func TestConnectionHTTP429RetryAfter(t *testing.T) {
	t.Run("endpoint_retry_after_and_cap", func(t *testing.T) {
		now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		c := newConnection(config{
			appID: testAppID,
			now:   func() time.Time { return now },
		}, nil)
		c.randInt64N = func(int64) int64 { return 0 }

		err45 := &larkauth.Error{
			Kind:       larkauth.ErrKindRateLimited,
			Op:         "endpoint",
			Code:       botcodec.CodeRateLimited,
			RetryAfter: 45 * time.Second,
		}
		if got := c.reconnectWait(err45, minBackoff); got != 45*time.Second {
			t.Fatalf("45s Retry-After wait = %v, want 45s", got)
		}

		errHuge := &larkauth.Error{
			Kind:       larkauth.ErrKindRateLimited,
			Op:         "endpoint",
			Code:       botcodec.CodeRateLimited,
			RetryAfter: 24 * time.Hour,
		}
		if got := c.reconnectWait(errHuge, minBackoff); got != botcodec.WSMaxRetryAfterWait {
			t.Fatalf("capped Retry-After wait = %v, want %v", got, botcodec.WSMaxRetryAfterWait)
		}
	})

	t.Run("dial_http_429_retry_after", func(t *testing.T) {
		now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		plat := &scriptedPlatform{
			endpoint: func(int) (larkauth.Endpoint, error) {
				return larkauth.Endpoint{URL: "wss://open.feishu.cn/ws?service_id=1&ticket=top_secret"}, nil
			},
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var gotWait time.Duration
		var logs []string
		c := newConnection(config{
			appID:    testAppID,
			domain:   "https://open.feishu.cn",
			platform: plat,
			now:      func() time.Time { return now },
			wait: func(_ context.Context, d time.Duration) error {
				gotWait = d
				cancel()
				return context.Canceled
			},
			logf: func(format string, args ...any) {
				logs = append(logs, fmt.Sprintf(format, args...))
			},
		}, nil)
		c.randInt64N = func(int64) int64 { return 0 }
		c.dial = func(_ context.Context, rawURL string) (wsTransport, func(), *http.Response, error) {
			resp := &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Header:     http.Header{"Retry-After": []string{"75"}},
			}
			return nil, nil, resp, &url.Error{Op: "Get", URL: rawURL, Err: errors.New("429 too many requests")}
		}

		if err := c.Run(ctx); err != nil {
			t.Fatalf("Run returned %v", err)
		}
		if gotWait != 75*time.Second {
			t.Fatalf("dial 429 Retry-After wait = %v, want 75s", gotWait)
		}
		joined := strings.Join(logs, "\n")
		if strings.Contains(joined, "top_secret") {
			t.Fatalf("dial 429 log %q leaked ticket secret", joined)
		}
	})
}

func TestRapidConnectionSanitizeAndDelay(t *testing.T) {
	schemes := []string{"http", "https", "ws", "wss", "HTTP", "HTTPS", "WS", "WSS"}
	hosts := []string{
		"msg-frontier.feishu.cn",
		"msg-frontier.larksuite.com:443",
		"127.0.0.1:8080",
		"[::1]:8080",
	}
	paths := []string{"", "/", "/ws", "/ws/v2", "/callback/ws/v2"}
	secretKeys := []string{"ticket", "access_key", "service_id", "device_id", "sig", "token"}
	intBoundaries := []int{
		math.MinInt, -100, -1, 0, 1, 4, 5, 9, 10, 30, 60, 61, 600, 601, math.MaxInt32, math.MaxInt,
		int(math.MaxInt64/int64(time.Second)) + 1,
	}
	authCodes := []int{1000040345, 10003, 10014, 99991660, 99991665}

	rapid.Check(t, func(rt *rapid.T) {
		// Part 1: URL & handshake error sanitization never leaks credentials/queries/fragments.
		scheme := rapid.SampledFrom(schemes).Draw(rt, "scheme")
		host := rapid.SampledFrom(hosts).Draw(rt, "host")
		path := rapid.SampledFrom(paths).Draw(rt, "path")

		var secrets []string
		userPrefix := ""
		if rapid.Bool().Draw(rt, "hasUserinfo") {
			user := "usr_" + rapid.StringMatching(`[a-z0-9]{6,10}`).Draw(rt, "user")
			pass := "pwd_" + rapid.StringMatching(`[a-z0-9]{6,10}`).Draw(rt, "pass")
			userPrefix = user + ":" + pass + "@"
			secrets = append(secrets, user, pass)
		}

		paramCount := rapid.IntRange(1, 5).Draw(rt, "paramCount")
		params := make([]string, 0, paramCount)
		for i := range paramCount {
			k := rapid.SampledFrom(secretKeys).Draw(rt, fmt.Sprintf("key_%d", i))
			v := "sec_" + rapid.StringMatching(`[a-zA-Z0-9_-]{8,14}`).Draw(rt, fmt.Sprintf("val_%d", i))
			if rapid.Bool().Draw(rt, fmt.Sprintf("badEsc_%d", i)) {
				v = "%ZZ" + v
			}
			params = append(params, k+"="+v)
			secrets = append(secrets, v, k+"=")
		}

		frag := ""
		if rapid.Bool().Draw(rt, "hasFrag") {
			f := "frag_" + rapid.StringMatching(`[a-zA-Z0-9]{6,10}`).Draw(rt, "frag")
			frag = "#" + f
			secrets = append(secrets, f)
		}

		rawURL := scheme + "://" + userPrefix + host + path + "?" + strings.Join(params, "&") + frag
		wantClean := strings.ToLower(scheme) + "://" + host + path

		var sentinel error
		switch rapid.IntRange(0, 2).Draw(rt, "sentinel") {
		case 1:
			sentinel = context.Canceled
		case 2:
			sentinel = context.DeadlineExceeded
		}
		leaf := sentinel
		if leaf == nil {
			leaf = errors.New("connection reset by peer")
		}

		var orig error
		switch rapid.IntRange(0, 4).Draw(rt, "errShape") {
		case 0:
			orig = &url.Error{Op: "Get", URL: rawURL, Err: leaf}
		case 1:
			orig = fmt.Errorf("failed to WebSocket dial: %w", &url.Error{Op: "Get", URL: rawURL, Err: leaf})
		case 2:
			orig = &url.Error{Op: "Get", URL: rawURL, Err: &url.Error{Op: "dial", URL: rawURL, Err: leaf}}
		case 3:
			orig = fmt.Errorf("dial (%s): %w", rawURL, leaf)
		default:
			orig = errors.Join(&url.Error{Op: "Get", URL: rawURL, Err: leaf}, fmt.Errorf("redirect %q", rawURL))
		}

		var resp *http.Response
		var statusCode int
		useHandshakeHdr := rapid.Bool().Draw(rt, "useHandshakeHdr")
		if rapid.Bool().Draw(rt, "hasResp") {
			statusCode = rapid.SampledFrom([]int{400, 401, 403, 429, 500, 502, 503}).Draw(rt, "status")
			resp = &http.Response{StatusCode: statusCode, Header: http.Header{}}
			if useHandshakeHdr {
				resp.Header.Set("Handshake-Status", fmt.Sprintf("%d\r\n", statusCode))
				resp.Header.Set("Handshake-Msg", "err "+rawURL+" /rel?ticket="+secrets[0])
			}
		}

		sanitized := sanitizeDialError(orig, resp)
		if sanitized == nil {
			rt.Fatal("sanitizeDialError returned nil for non-nil error")
		}
		msg := sanitized.Error()
		for _, secret := range secrets {
			if strings.Contains(msg, secret) {
				rt.Fatalf("sanitized error %q leaked %q", msg, secret)
			}
		}
		if strings.ContainsAny(msg, "?#") {
			rt.Fatalf("sanitized error %q retained ? or # delimiter", msg)
		}
		if useHandshakeHdr && resp != nil {
			if !strings.HasPrefix(msg, "handshake: ") {
				rt.Fatalf("expected handshake prefix, got %q", msg)
			}
			detail := strings.TrimPrefix(msg, "handshake: ")
			if sentinel != nil {
				detail = strings.TrimSuffix(detail, ": "+cleanErrorCause(orig).Error())
			}
			if len(detail) > maxHandshakeHeaderBytes {
				rt.Fatalf("handshake detail length %d > %d", len(detail), maxHandshakeHeaderBytes)
			}
			if !utf8.ValidString(detail) {
				rt.Fatalf("handshake detail is not valid UTF-8: %q", detail)
			}
			for _, r := range detail {
				if unicode.IsControl(r) {
					rt.Fatalf("handshake detail contains control rune %U: %q", r, detail)
				}
			}
		} else {
			if !strings.Contains(strings.ToLower(msg), wantClean) {
				rt.Fatalf("sanitized error %q lost clean URL %q", msg, wantClean)
			}
			if statusCode > 0 && !strings.Contains(msg, fmt.Sprintf("%d", statusCode)) {
				rt.Fatalf("sanitized error %q lost HTTP status %d", msg, statusCode)
			}
		}
		if sentinel != nil && !errors.Is(sanitized, sentinel) {
			rt.Fatalf("sanitized error %q lost errors.Is(%v)", msg, sentinel)
		}
		var ue *url.Error
		if errors.As(sanitized, &ue) {
			for _, secret := range secrets {
				if strings.Contains(ue.URL, secret) {
					rt.Fatalf("unwrapped url.Error.URL %q leaked %q", ue.URL, secret)
				}
			}
			if strings.ContainsAny(ue.URL, "?#@") {
				rt.Fatalf("unwrapped url.Error.URL %q retained sensitive delimiter", ue.URL)
			}
		}

		// Part 2: Policy clamping and reconnect delay are strictly bounded and overflow-free.
		drawInt := func(label string) int {
			if rapid.Bool().Draw(rt, label+"_boundary") {
				return rapid.SampledFrom(intBoundaries).Draw(rt, label+"_val")
			}
			return rapid.Int().Draw(rt, label+"_any")
		}

		c := newConnection(config{now: func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }}, nil)
		steps := rapid.IntRange(1, 5).Draw(rt, "policySteps")
		for i := range steps {
			prevPing := c.pingInterval()
			prevInterval, prevNonce := c.reconnectPolicy()
			pingSec := drawInt(fmt.Sprintf("ping_%d", i))
			intervalSec := drawInt(fmt.Sprintf("interval_%d", i))
			nonceSec := drawInt(fmt.Sprintf("nonce_%d", i))

			c.mu.Lock()
			c.setPingLocked(pingSec)
			c.applyReconnectPolicyLocked(intervalSec, nonceSec)
			c.mu.Unlock()

			gotPing := c.pingInterval()
			if pingSec <= 0 && gotPing != prevPing {
				rt.Fatalf("non-positive ping %d overwrote %v -> %v", pingSec, prevPing, gotPing)
			}
			if gotPing < minPing || gotPing > maxPing {
				rt.Fatalf("ping %v outside [%v, %v]", gotPing, minPing, maxPing)
			}
			if 2*gotPing+pongGrace <= 0 {
				rt.Fatalf("ping %v overflowed read deadline", gotPing)
			}

			gotInterval, gotNonce := c.reconnectPolicy()
			if intervalSec <= 0 && gotInterval != prevInterval {
				rt.Fatalf("non-positive interval %d overwrote %v -> %v", intervalSec, prevInterval, gotInterval)
			}
			if intervalSec <= 0 && nonceSec <= 0 && gotNonce != prevNonce {
				rt.Fatalf("non-positive policy overwrote nonce %v -> %v", prevNonce, gotNonce)
			}
			if gotInterval != 0 && (gotInterval < botcodec.WSMinReconnectInterval || gotInterval > botcodec.WSMaxReconnectInterval) {
				rt.Fatalf("reconnectInterval %v outside [%v, %v]", gotInterval, botcodec.WSMinReconnectInterval, botcodec.WSMaxReconnectInterval)
			}
			if gotNonce < 0 || gotNonce > botcodec.WSMaxReconnectNonce {
				rt.Fatalf("reconnectNonce %v outside [0, %v]", gotNonce, botcodec.WSMaxReconnectNonce)
			}
		}

		rawRand := rapid.Int64().Draw(rt, "rawRand")
		c.randInt64N = func(int64) int64 { return rawRand }
		backoff := time.Duration(rapid.Int64().Draw(rt, "backoff"))

		var waitErr error
		switch rapid.IntRange(0, 3).Draw(rt, "waitErrKind") {
		case 0:
			waitErr = errors.New("disconnect")
		case 1:
			code := rapid.SampledFrom(authCodes).Draw(rt, "authCode")
			waitErr = &larkauth.Error{Kind: larkauth.ErrKindAuth, Op: "endpoint", Code: code}
		case 2:
			retryAfter := time.Duration(rapid.Int64().Draw(rt, "retryAfter"))
			waitErr = &larkauth.Error{Kind: larkauth.ErrKindRateLimited, Op: "endpoint", RetryAfter: retryAfter}
		default:
			code := rapid.Int().Draw(rt, "anyCode")
			retryAfter := time.Duration(rapid.Int64().Draw(rt, "anyRetryAfter"))
			waitErr = &larkauth.Error{Kind: "other", Op: "endpoint", Code: code, RetryAfter: retryAfter}
		}

		delay := c.reconnectWait(waitErr, backoff)
		if delay < 0 || delay > botcodec.WSMaxReconnectDelay {
			rt.Fatalf("reconnectWait = %v outside [0, %v]", delay, botcodec.WSMaxReconnectDelay)
		}
		if botcodec.WSEndpointAuthRejected(errorCode(waitErr)) && delay < botcodec.WSAuthRejectionCooldown {
			rt.Fatalf("auth rejection delay = %v < %v", delay, botcodec.WSAuthRejectionCooldown)
		}
	})
}
