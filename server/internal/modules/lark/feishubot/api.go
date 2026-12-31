package feishubot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/extensions/lark/botcodec"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
)

// Client makes the app's REST calls with a tenant access token it keeps fresh.
type Client struct {
	appID, appSecret string
	// tokens, when set, supplies the tenant tokens and the long connection's address instead of appSecret (then "").
	tokens botcard.TokenSource
	domain string
	http   *http.Client

	mu          sync.Mutex
	token       string
	console     string // the developer console this client links out to, when not what the domain says (tests)
	expires     time.Time
	refresh     chan struct{}
	generation  uint64
	now         func() time.Time
	logf        func(string, ...any)
	writeQPSSet bool
	writeQPS    float64
	writeBurst  int
	quotaPause  *botcodec.QuotaPause
	writePacer  *botcodec.WritePacer
}

// QuotaPausedError reports that outbound calls are paused after Feishu/Lark reported monthly quota exhaustion.
type QuotaPausedError = botcodec.QuotaPausedError

func New(appID, appSecret, domain string) *Client {
	return &Client{appID: appID, appSecret: appSecret, domain: ResolveDomain(domain), http: &http.Client{Timeout: 30 * time.Second}}
}

// NewWithTokens is a client of the app whose tokens come from tokens instead of the app secret: it never holds or sends
// one, and a failure of tokens fails the call (docs/extensions/lark-token-providers.md).
func NewWithTokens(appID string, tokens botcard.TokenSource, domain string) *Client {
	return &Client{appID: appID, tokens: tokens, domain: ResolveDomain(domain), http: &http.Client{Timeout: 30 * time.Second}}
}

// WithHTTP replaces the HTTP client (tests).
func (c *Client) WithHTTP(h *http.Client) *Client {
	c.http = h
	return c
}

// WithNow replaces the clock used for quota pause and write pacing (tests).
func (c *Client) WithNow(now func() time.Time) *Client {
	c.mu.Lock()
	c.now, c.quotaPause, c.writePacer = now, nil, nil
	c.mu.Unlock()
	return c
}

// WithWriteRate configures the outbound write token bucket (qps <= 0 disables pacing).
func (c *Client) WithWriteRate(qps float64, burst int) *Client {
	c.mu.Lock()
	c.writeQPSSet, c.writeQPS, c.writeBurst, c.writePacer = true, qps, burst, nil
	c.mu.Unlock()
	return c
}

// WithLogf replaces the logger used for quota pause notices (tests).
func (c *Client) WithLogf(logf func(string, ...any)) *Client {
	c.mu.Lock()
	c.logf = logf
	c.mu.Unlock()
	return c
}

func (c *Client) quota() *botcodec.QuotaPause {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.quotaPause == nil {
		c.quotaPause = botcodec.NewQuotaPause(c.now)
	}
	return c.quotaPause
}

func (c *Client) pacer() *botcodec.WritePacer {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.writePacer == nil {
		qps, burst := botcodec.DefaultWriteQPS, botcodec.DefaultWriteBurst
		if c.writeQPSSet {
			qps, burst = c.writeQPS, c.writeBurst
		}
		c.writePacer = botcodec.NewWritePacer(qps, burst, c.now)
	}
	return c.writePacer
}

func (c *Client) recordQuotaRefusal() {
	resumeAt, opened := c.quota().RecordRefusal()
	if !opened {
		return
	}
	c.mu.Lock()
	logf := c.logf
	c.mu.Unlock()
	if logf == nil {
		logf = log.Printf
	}
	logf("feishu bot: monthly API quota exceeded (%d) for app %s; pausing calls until %s",
		botcodec.CodeMonthlyQuotaExceeded, c.appID, resumeAt.UTC().Format(time.RFC3339))
}

func (c *Client) AppID() string { return c.appID }

func (c *Client) Domain() string { return c.domain }

func (c *Client) tenantToken(ctx context.Context, fresh bool) (string, error) {
	var waited bool
	var generation uint64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		c.mu.Lock()
		if waited {
			// A successful exchange since we joined satisfies even a forced refresh.
			// Failure leaves the generation unchanged, so try with our own context.
			fresh = c.generation == generation
		}
		if pending := c.refresh; pending != nil {
			waited, generation = true, c.generation
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-pending:
				// Recheck the current exchange and cache; this result may be superseded.
				continue
			}
		}
		if !fresh && c.token != "" && time.Now().Before(c.expires) {
			token := c.token
			c.mu.Unlock()
			return token, nil
		}
		pending := make(chan struct{})
		c.refresh = pending
		c.mu.Unlock()

		token, expires, err := c.fetchTenantToken(ctx)
		c.mu.Lock()
		if err == nil {
			c.token, c.expires = token, expires
			c.generation++
		}
		c.refresh = nil
		close(pending)
		c.mu.Unlock()
		return token, err
	}
}

// finalTokenError is a token failure the token source says asking again soon cannot fix (an extension that is missing,
// refused, answered something unusable or is over its rate): a call stops at it instead of retrying with backoff.
type finalTokenError interface{ FinalToken() bool }

// isPermanentTokenError reports permanent tenant-token credential/app-status codes (excluding refreshable
// token codes 99991661, 99991663, 99991664). Apply only in the token-fetch error path.
func isPermanentTokenError(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.Code {
	case 10003, 10014, 20001, 99991660, 99991665:
		return true
	}
	return false
}

// retryableTokenError reports whether a token-fetch error is transient and safe to retry in Resource.
// Monthly quota exhaustion (99991403) is handled separately so it trips the quota pause immediately.
func retryableTokenError(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil || isPermanentTokenError(err) {
		return false
	}
	var final finalTokenError
	if errors.As(err, &final) && final.FinalToken() {
		return false
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		c := apiErr.Code
		return c == 0 || c == codeRateLimited || c == codeOpRateLimited || c == http.StatusTooManyRequests || (c >= http.StatusInternalServerError && c < 600)
	}
	return true
}

// fetchTenantToken performs HTTP outside the cache lock using the refreshing caller's context.
func (c *Client) fetchTenantToken(ctx context.Context) (string, time.Time, error) {
	if c.tokens != nil {
		token, lifetime, err := c.tokens.TenantToken(ctx)
		if err != nil {
			return "", time.Time{}, err
		}
		if token == "" {
			return "", time.Time{}, &APIError{Op: "token", Msg: "the token source answered no token"}
		}
		return token, time.Now().Add(max(lifetime-300*time.Second, 60*time.Second)), nil
	}
	body, _ := json.Marshal(map[string]string{"app_id": c.appID, "app_secret": c.appSecret})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.domain+"/open-apis/auth/v3/tenant_access_token/internal", bytes.NewReader(body))
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", time.Time{}, err
	}
	defer resp.Body.Close()
	var out struct {
		Code   int    `json:"code"`
		Msg    string `json:"msg"`
		Token  string `json:"tenant_access_token"`
		Expire int    `json:"expire"`
	}
	if err := decodeBoundedJSON(resp.Body, controlResponseLimit, &out); err != nil {
		return "", time.Time{}, fmt.Errorf("feishu token: HTTP %d: %w", resp.StatusCode, err)
	}
	if out.Code != 0 || out.Token == "" {
		return "", time.Time{}, &APIError{Op: "token", Code: out.Code, Msg: out.Msg}
	}
	return out.Token, time.Now().Add(time.Duration(max(out.Expire-300, 60)) * time.Second), nil
}

const controlResponseLimit = 1 << 20

// decodeBoundedJSON rejects an over-limit body, including a valid JSON prefix followed by padding.
func decodeBoundedJSON(r io.Reader, limit int64, out any) error {
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return fmt.Errorf("JSON response exceeds %d bytes", limit)
	}
	return json.Unmarshal(raw, out)
}

// HTTPStatusError records a Feishu HTTP status failure without carrying any response body or credentials: the
// operation, the status (HTTPStatus) and the decode error behind it, if any (Unwrap).
type HTTPStatusError struct {
	op     string
	status int
	err    error
}

// NewHTTPStatusError is op's failure with HTTP status, wrapping err (nil when there is none).
func NewHTTPStatusError(op string, status int, err error) *HTTPStatusError {
	return &HTTPStatusError{op: op, status: status, err: err}
}

func (e *HTTPStatusError) Error() string {
	if e.err != nil {
		return fmt.Sprintf("feishu %s: HTTP %d: %v", e.op, e.status, e.err)
	}
	return fmt.Sprintf("feishu %s: HTTP %d", e.op, e.status)
}

func (e *HTTPStatusError) Unwrap() error   { return e.err }
func (e *HTTPStatusError) HTTPStatus() int { return e.status }

// MissingRealtimeEndpointError reports that GET /open-apis/vc/v1/realtime/endpoint succeeded without a
// recognized WebSocket URL field. ResponseKeys holds only sanitized top-level JSON key names, never field values.
type MissingRealtimeEndpointError struct {
	keys []string
}

// NewMissingRealtimeEndpointError is the failure of a response whose top-level keys were keys (sanitized names only).
func NewMissingRealtimeEndpointError(keys []string) *MissingRealtimeEndpointError {
	return &MissingRealtimeEndpointError{keys: keys}
}

func (e *MissingRealtimeEndpointError) Error() string {
	return "feishu realtime endpoint: response did not contain websocket_url"
}

func (e *MissingRealtimeEndpointError) ResponseKeys() []string { return e.keys }

const (
	codeRateLimited      = botcodec.CodeRateLimited      // the open platform's rate-limit body code
	codeOpRateLimited    = 230429                        // operation-level frequency-limit body code
	codeChatRateLimited  = botcodec.CodeChatRateLimited  // 5 messages a second into one chat or to one user; also a message updated too often
	codeMessageBeingSent = botcodec.CodeMessageBeingSent // message is still being sent; idempotent POST with uuid may retry
	chatLimitWindow      = time.Second                   // 230020's window: a retry waits at least this long
	callMaxAttempts      = 3                             // includes the first attempt; callSleep is swapped in tests, so no t.Parallel here
	callMaxRetryWait     = 60 * time.Second              // a server-requested wait longer than this ends the retries instead of hanging on it
)

var (
	callBackoff = []time.Duration{200 * time.Millisecond, 500 * time.Millisecond}
	callSleep   = func(ctx context.Context, d time.Duration) error {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		}
	}
)

// call sends one JSON request and decodes {code, msg, data} into out. Non-POST is safe to repeat; POST retries through callRetry only with an idempotency uuid.
func (c *Client) call(ctx context.Context, op, method, path string, in, out any) error {
	return c.callRetry(ctx, op, method, path, in, out, method != http.MethodPost)
}

func (c *Client) callRetry(ctx context.Context, op, method, path string, in, out any, idempotent bool) error {
	var payload []byte
	if in != nil {
		payload, _ = json.Marshal(in)
	}
	return c.callBody(ctx, op, method, path, payload, "application/json; charset=utf-8", out, idempotent)
}

func (c *Client) callBody(ctx context.Context, op, method, path string, payload []byte, contentType string, out any, idempotent bool) error {
	return c.callBodyAs(ctx, c.tenantToken, true, op, method, path, payload, contentType, out, idempotent)
}

// callBodyAs is callBody with the access token token gives (the app's tenant token, or a user's). refreshable says a
// token Feishu refuses may be fetched fresh and the call made again (the tenant token); a user's token handed in as it
// is is not, so a refusal is not sent a second time with the same token.
func (c *Client) callBodyAs(ctx context.Context, token func(context.Context, bool) (string, error), refreshable bool, op, method, path string, payload []byte, contentType string, out any, idempotent bool) error {
	var lastErr error
	giveUp := func() error {
		if e := ctx.Err(); e != nil {
			return e // a cancel during the waits wins over the stored error
		}
		return lastErr
	}
	refreshed := false             // a forced refresh is allowed once, independently of transient attempts
	forcedFresh, waits := false, 0 // forcedFresh makes the next token fetch bypass the cache (after a tokenGone answer); waits counts backoff slots used
	for attempt := 0; attempt < callMaxAttempts; attempt++ {
		gen, err := c.quota().Allow()
		if err != nil {
			return err
		}
		tok, err := token(ctx, forcedFresh)
		if err != nil {
			if errorCode(err) == botcodec.CodeMonthlyQuotaExceeded {
				c.recordQuotaRefusal()
				return err
			}
			var final finalTokenError
			if errors.As(err, &final) && final.FinalToken() {
				return err // asking the token source again in a moment cannot change its answer
			}
			if isPermanentTokenError(err) {
				return err // permanent app credential or status failure; retrying cannot fix it
			}
			// Idempotent endpoint and unsent body: keep forcedFresh on failure so a forced fetch retries, never replays the stale token.
			lastErr = err
			if !c.waitRetry(ctx, attempt, waits, 0) {
				return giveUp()
			}
			waits++
			continue
		}
		forcedFresh = false // the fresh token is cached; a later transient retry reuses it
		if botcodec.IsWriteMethod(method) {
			if err := c.pacer().Wait(ctx); err != nil {
				return err
			}
		}
		var body io.Reader
		if payload != nil {
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.domain+path, body)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if payload != nil {
			req.Header.Set("Content-Type", contentType)
		}
		retry, after := false, time.Duration(0)
		resp, err := c.http.Do(req)
		switch {
		case err != nil:
			if ctx.Err() != nil { // a done context: retrying cannot help
				return err
			}
			lastErr, retry = err, true
		default:
			after = botcodec.RetryWait(resp.Header, resp.StatusCode, 0, chatLimitWindow)
			raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
			resp.Body.Close()
			switch {
			case readErr != nil:
				if ctx.Err() != nil {
					return readErr
				}
				lastErr, retry = readErr, true
			default:
				var env struct {
					Code int             `json:"code"`
					Msg  string          `json:"msg"`
					Data json.RawMessage `json:"data"`
				}
				jerr := json.Unmarshal(raw, &env)
				after = botcodec.RetryWait(resp.Header, resp.StatusCode, env.Code, chatLimitWindow)
				switch {
				case jerr != nil: // a gateway's HTML page on 429/5xx is transient; other non-JSON answers fail at once
					lastErr = NewHTTPStatusError(op, resp.StatusCode, jerr)
					retry = resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
				case env.Code == botcodec.CodeMonthlyQuotaExceeded:
					c.recordQuotaRefusal()
					return &APIError{Op: op, Code: env.Code, Msg: env.Msg}
				case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
					if env.Code != 0 { // a parseable body on 429/5xx still means the request did not land
						lastErr = NewHTTPStatusError(op, resp.StatusCode, &APIError{Op: op, Code: env.Code, Msg: env.Msg})
					} else {
						lastErr = NewHTTPStatusError(op, resp.StatusCode, nil)
					}
					retry = true
				case env.Code != 0:
					if refreshable && tokenGone(env.Code) && !refreshed && attempt+1 < callMaxAttempts {
						refreshed, forcedFresh = true, true
						continue // one fresh token, one immediate retry, no backoff slot spent
					}
					lastErr = &APIError{Op: op, Code: env.Code, Msg: env.Msg}
					// Per-chat rate limits (230020) and in-flight sends (230049) retry only on an idempotent POST with a uuid.
					retry = env.Code == codeRateLimited || env.Code == codeOpRateLimited || (env.Code == codeChatRateLimited || env.Code == codeMessageBeingSent) && method == http.MethodPost
				case resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices:
					// A gateway's JSON may omit code or report zero despite rejecting the request.
					// Keep its body out of the error and never decode it as a successful receipt.
					lastErr = NewHTTPStatusError(op, resp.StatusCode, nil)
				default:
					c.quota().RecordSuccess(gen)
					switch {
					case out == nil:
						return nil
					case len(env.Data) > 0 && string(env.Data) != "null":
						return json.Unmarshal(env.Data, out)
					default:
						return json.Unmarshal(raw, out)
					}
				}
			}
		}
		if updatesMessage(method) {
			after = 0 // the short backoff only: a longer wait the server names is the caller's (updatesMessage)
		}
		if !idempotent || !retry || !c.waitRetry(ctx, attempt, waits, after) {
			return giveUp()
		}
		waits++
	}
	return lastErr
}

// updatesMessage: a card update (PATCH) or an agent message's append (PUT). Such a call is retried on the short backoff
// only and does not sit out a longer wait the server names (x-ogw-ratelimit-reset, Retry-After): once the tries are
// used up, its caller gets the rate-limit error, backs off on RateLimited and sends what is newest by then. The
// progress tick makes these calls while it holds the run's progress lock, so waiting out a throttle window here would
// hold back the run's answer.
func updatesMessage(method string) bool {
	return method == http.MethodPatch || method == http.MethodPut
}

// waitRetry applies +/-25% jittered backoff (or a longer wait the server asked for) and reports whether to try once more.
// A wait that would outlast ctx's deadline is not started: the caller gets the last answer's error (a rate limit it can
// back off on) now, rather than a bare deadline error once the wait has used up its time.
func (c *Client) waitRetry(ctx context.Context, attempt, n int, after time.Duration) bool {
	if attempt+1 >= callMaxAttempts || n >= len(callBackoff) || after > callMaxRetryWait {
		return false
	}
	base := callBackoff[n]
	d := max(base*3/4+time.Duration(rand.Int64N(int64(base/2))), after) // the server's throttle window wins over the short backoff
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < d {
		return false
	}
	return callSleep(ctx, d) == nil
}

func (c *Client) BotInfo(ctx context.Context) (BotInfo, error) {
	var out struct {
		Bot BotInfo `json:"bot"`
	}
	err := c.call(ctx, "bot info", http.MethodGet, "/open-apis/bot/v3/info", nil, &out)
	return out.Bot, err
}

type sent struct {
	MessageID string `json:"message_id"`
	ChatID    string `json:"chat_id"`
}

// Send posts a message to a user (idType "open_id") or into a chat ("chat_id"); uuid (≤ 50 chars, may be "") makes
// a retried send land once.
func (c *Client) Send(ctx context.Context, idType, id, msgType, content, uuid string) (string, error) {
	var out sent
	in := map[string]any{"receive_id": id, "msg_type": msgType, "content": content}
	if uuid != "" {
		in["uuid"] = uuid
	}
	// uuid makes a retried send land once: with it, transient failures are retried; without it, a POST is not.
	err := c.callRetry(ctx, "send", http.MethodPost, "/open-apis/im/v1/messages?receive_id_type="+url.QueryEscape(idType), in, &out, uuid != "")
	return out.MessageID, err
}

// SendUser posts a message to a user by open id, and gives the chat it landed in: the bot's private chat with them,
// which the platform makes on the first message.
func (c *Client) SendUser(ctx context.Context, openID, msgType, content, uuid string) (messageID, chatID string, err error) {
	var out sent
	in := map[string]any{"receive_id": openID, "msg_type": msgType, "content": content}
	if uuid != "" {
		in["uuid"] = uuid
	}
	err = c.callRetry(ctx, "send", http.MethodPost, "/open-apis/im/v1/messages?receive_id_type=open_id", in, &out, uuid != "")
	return out.MessageID, out.ChatID, err
}

// Reply answers a message (quoting it); inThread puts the answer in the message's thread.
func (c *Client) Reply(ctx context.Context, messageID, msgType, content, uuid string, inThread bool) (string, error) {
	var out sent
	in := map[string]any{"msg_type": msgType, "content": content}
	if uuid != "" {
		in["uuid"] = uuid
	}
	if inThread {
		in["reply_in_thread"] = true
	}
	err := c.callRetry(ctx, "reply", http.MethodPost, "/open-apis/im/v1/messages/"+url.PathEscape(messageID)+"/reply", in, &out, uuid != "")
	return out.MessageID, err
}

const (
	codeInvalidEmojiType = 231001 // Feishu IM reaction error: invalid emoji_type (case-sensitive, e.g. THUMBSUP)
	maxEmojiTypeRunes    = 128
)

// React puts an emoji under a message (emoji_type: OK, DONE, OnIt…) and returns the reaction's id.
func (c *Client) React(ctx context.Context, messageID, emoji string) (string, error) {
	if strings.TrimSpace(emoji) == "" {
		return "", &APIError{Op: "react", Code: codeInvalidEmojiType, Msg: "invalid emoji_type: empty (Feishu emoji_type values are required and case-sensitive, e.g. THUMBSUP)"}
	}
	var out struct {
		ReactionID string `json:"reaction_id"`
	}
	err := c.call(ctx, "react", http.MethodPost, "/open-apis/im/v1/messages/"+url.PathEscape(messageID)+"/reactions",
		map[string]any{"reaction_type": map[string]string{"emoji_type": emoji}}, &out)
	if err != nil {
		return "", classifyReactionError(emoji, err)
	}
	return out.ReactionID, nil
}

// sanitizeEmojiType strips control/line-separator runes, trims outer whitespace, and caps length to maxEmojiTypeRunes valid UTF-8 runes.
func sanitizeEmojiType(raw string) string {
	var b strings.Builder
	n, started := 0, false
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			continue
		}
		if !started {
			if unicode.IsSpace(r) {
				continue
			}
			started = true
		}
		if n >= maxEmojiTypeRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

// classifyReactionError enriches Feishu 231001 errors with sanitized emoji and case-sensitivity guidance.
func classifyReactionError(emoji string, err error) error {
	var apiErr *APIError
	if err == nil || !errors.As(err, &apiErr) || apiErr.Code != codeInvalidEmojiType {
		return err
	}
	op := apiErr.Op
	if op == "" {
		op = "react"
	}
	msg := "invalid emoji_type: empty (Feishu emoji_type values are required and case-sensitive, e.g. THUMBSUP)"
	if safe := sanitizeEmojiType(emoji); safe != "" {
		msg = fmt.Sprintf("invalid emoji_type %q (Feishu emoji_type values are case-sensitive, e.g. THUMBSUP)", safe)
	}
	classified := &APIError{Op: op, Code: apiErr.Code, Msg: msg}
	var httpErr *HTTPStatusError
	if errors.As(err, &httpErr) {
		return NewHTTPStatusError(op, httpErr.HTTPStatus(), classified)
	}
	return classified
}

// Unreact takes a reaction away.
func (c *Client) Unreact(ctx context.Context, messageID, reactionID string) error {
	return c.call(ctx, "unreact", http.MethodDelete, "/open-apis/im/v1/messages/"+url.PathEscape(messageID)+"/reactions/"+url.PathEscape(reactionID), nil, nil)
}

// Pin pins a message in its chat (needs im:message.pins:write_only).
func (c *Client) Pin(ctx context.Context, messageID string) error {
	return c.call(ctx, "pin", http.MethodPost, "/open-apis/im/v1/pins", map[string]any{"message_id": messageID}, nil)
}

// Unpin takes a message off its chat's pins.
func (c *Client) Unpin(ctx context.Context, messageID string) error {
	return c.call(ctx, "unpin", http.MethodDelete, "/open-apis/im/v1/pins/"+url.PathEscape(messageID), nil, nil)
}

// pinsPagesMost bounds how many pages of a chat's pins are read (50 each).
const pinsPagesMost = 4

// Pins are a chat's pins, newest first (needs im:message.pins:read).
func (c *Client) Pins(ctx context.Context, chatID string) ([]Pin, error) {
	var all []Pin
	token := ""
	for range pinsPagesMost {
		var out struct {
			Items     []Pin  `json:"items"`
			HasMore   bool   `json:"has_more"`
			PageToken string `json:"page_token"`
		}
		path := "/open-apis/im/v1/pins?page_size=50&chat_id=" + url.QueryEscape(chatID)
		if token != "" {
			path += "&page_token=" + url.QueryEscape(token)
		}
		if err := c.call(ctx, "pins", http.MethodGet, path, nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Items...)
		if !out.HasMore || out.PageToken == "" {
			break
		}
		token = out.PageToken
	}
	return all, nil
}

// ChatKind is a chat's chat_mode ("group", "topic", "p2p") and group_message_type ("chat", "thread"), read with
// GET /open-apis/im/v1/chats/:chat_id (needs im:chat:readonly, or the bot being in the chat).
func (c *Client) ChatKind(ctx context.Context, chatID string) (chatMode, groupMessageType string, err error) {
	var out struct {
		ChatMode         string `json:"chat_mode"`
		GroupMessageType string `json:"group_message_type"`
	}
	if err := c.call(ctx, "chat", http.MethodGet, "/open-apis/im/v1/chats/"+url.PathEscape(chatID), nil, &out); err != nil {
		return "", "", err
	}
	return out.ChatMode, out.GroupMessageType, nil
}

// InChat asks about the principal of this client's tenant token, the bot.
func (c *Client) InChat(ctx context.Context, chatID string) (bool, error) {
	var out struct {
		InChat bool `json:"is_in_chat"`
	}
	err := c.call(ctx, "chat membership", http.MethodGet, "/open-apis/im/v1/chats/"+url.PathEscape(chatID)+"/members/is_in_chat", nil, &out)
	return err == nil && out.InChat, err
}

// Recall withdraws a message the bot sent.
func (c *Client) Recall(ctx context.Context, messageID string) error {
	return c.call(ctx, "recall", http.MethodDelete, "/open-apis/im/v1/messages/"+url.PathEscape(messageID), nil, nil)
}

// UpdateCard replaces a card the bot sent (shared cards: update_multi).
func (c *Client) UpdateCard(ctx context.Context, messageID, card string) error {
	return c.call(ctx, "update card", http.MethodPatch, "/open-apis/im/v1/messages/"+url.PathEscape(messageID), map[string]any{"content": card}, nil)
}

func (c *Client) Message(ctx context.Context, messageID string) ([]Item, error) {
	return c.message(ctx, messageID, false)
}

// MessageCardContent reads one interactive message with card_msg_content_type=user_card_content so Feishu returns
// the full Card JSON 2.0 payload instead of the simplified fallback. Callers must only opt in for single cards.
func (c *Client) MessageCardContent(ctx context.Context, messageID string) ([]Item, error) {
	return c.message(ctx, messageID, true)
}

func (c *Client) message(ctx context.Context, messageID string, userCardContent bool) ([]Item, error) {
	var out struct {
		Items []Item `json:"items"`
	}
	q := "?user_id_type=open_id"
	if userCardContent {
		q += "&card_msg_content_type=user_card_content"
	}
	err := c.call(ctx, "read message", http.MethodGet, "/open-apis/im/v1/messages/"+url.PathEscape(messageID)+q, nil, &out)
	return out.Items, err
}

// UserName is a user's name (contact API; needs a contact permission, so "" with an error when the app lacks it).
func (c *Client) UserName(ctx context.Context, openID string) (string, error) {
	var out struct {
		User struct {
			Name string `json:"name"`
		} `json:"user"`
	}
	err := c.call(ctx, "user", http.MethodGet, "/open-apis/contact/v3/users/"+url.PathEscape(openID)+"?user_id_type=open_id", nil, &out)
	return out.User.Name, err
}

// Resource downloads an image or file of a message the bot received (kind "image" or "file"); at most limit bytes.
// It is a GET, so like call it tries again on a throttled answer, a server failure or a dropped connection, and renews
// a stale token once. https://open.feishu.cn/document/server-docs/im-v1/message/get-2
func (c *Client) Resource(ctx context.Context, messageID, key, kind string, limit int64) ([]byte, string, error) {
	u := c.domain + "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "/resources/" + url.PathEscape(key) + "?type=" + url.QueryEscape(kind)
	var lastErr error
	refreshed := false
	forcedFresh, waits := false, 0
	for attempt := 0; attempt < callMaxAttempts; attempt++ {
		gen, err := c.quota().Allow()
		if err != nil {
			return nil, "", err
		}
		tok, err := c.tenantToken(ctx, forcedFresh)
		if err != nil {
			if errorCode(err) == botcodec.CodeMonthlyQuotaExceeded {
				c.recordQuotaRefusal()
				return nil, "", err
			}
			if !retryableTokenError(ctx, err) {
				return nil, "", err
			}
			// Keep forcedFresh on failure so a forced fetch retries instead of replaying a stale cached token.
			lastErr = err
			if !c.waitRetry(ctx, attempt, waits, 0) {
				if e := ctx.Err(); e != nil {
					return nil, "", e // a cancel during the wait wins over the stored error
				}
				return nil, "", lastErr
			}
			waits++
			continue
		}
		forcedFresh = false
		b, ct, retry, after, err := c.resourceOnce(ctx, u, tok, limit)
		var apiErr *APIError
		switch {
		case err == nil:
			c.quota().RecordSuccess(gen)
			return b, ct, nil
		case errors.As(err, &apiErr) && apiErr.Code == botcodec.CodeMonthlyQuotaExceeded:
			c.recordQuotaRefusal()
			return nil, "", err
		case errors.As(err, &apiErr) && tokenGone(apiErr.Code) && !refreshed && attempt+1 < callMaxAttempts:
			refreshed, forcedFresh = true, true
			continue // one fresh token, one immediate retry, no backoff slot spent
		case !retry:
			return nil, "", err
		}
		lastErr = err
		if !c.waitRetry(ctx, attempt, waits, after) {
			if e := ctx.Err(); e != nil {
				return nil, "", e // a cancel during the wait wins over the stored error
			}
			return nil, "", err
		}
		waits++
	}
	return nil, "", lastErr
}

const (
	codeResourceTooLarge      = 234037 // Feishu refused download because the file exceeds its limit
	codeResourceExternalGroup = 234009 // Feishu refused download due to external group permission restrictions
	codeResourceRestricted    = 234038 // Feishu refused download because the file is restricted
)

// resourceOnce makes one download. retry: the failure may pass (a throttle, a server failure, the connection); after:
// the wait the server asked for first.
func (c *Client) resourceOnce(ctx context.Context, u, tok string, limit int64) (b []byte, ct string, retry bool, after time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", false, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", ctx.Err() == nil, 0, err // a done context: retrying cannot help
	}
	defer resp.Body.Close()
	// Only a non-200 answer is an error. A 200 is the file whatever its type (a .json file the user sent comes
	// labeled application/json), as in the official SDK, which never reads a 200 download as an error.
	if resp.StatusCode != http.StatusOK {
		var env struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&env)
		if env.Code == 0 {
			env.Code, env.Msg = resp.StatusCode, http.StatusText(resp.StatusCode)
		}
		apiErr := &APIError{Op: "download", Code: env.Code, Msg: env.Msg}
		if env.Code == codeResourceTooLarge || resp.StatusCode == http.StatusRequestEntityTooLarge {
			return nil, "", false, 0, fmt.Errorf("%w: %w", ErrTooLarge, apiErr)
		}
		if env.Code == codeResourceExternalGroup || env.Code == codeResourceRestricted {
			return nil, "", false, 0, apiErr
		}
		retry = env.Code != botcodec.CodeMonthlyQuotaExceeded && (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 || env.Code == codeRateLimited || env.Code == codeOpRateLimited)
		after = botcodec.RetryWait(resp.Header, resp.StatusCode, env.Code, chatLimitWindow)
		return nil, "", retry, after, apiErr
	}
	if resp.ContentLength > limit { // said up front: refused without downloading it
		return nil, "", false, 0, fmt.Errorf("%w: larger than %d MB", ErrTooLarge, limit>>20)
	}
	b, err = io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, "", ctx.Err() == nil, 0, err
	}
	if int64(len(b)) > limit {
		return nil, "", false, 0, fmt.Errorf("%w: larger than %d MB", ErrTooLarge, limit>>20)
	}
	return b, resp.Header.Get("Content-Type"), false, 0, nil
}

// --- video conferencing (VC) bot meeting APIs ---

const (
	codeMeetingNotExist    = 121005 // transient invite->join race: retry up to meetingJoinMaxAttempts
	codeMeetingNotFound    = 131006 // meeting already ended / not found on leave: treat as success
	codeBotNotInMeeting    = 121104 // bot not in meeting on leave: treat as success
	codeMeetingEnded       = 20001  // bots/events sentinel when the meeting has ended
	meetingJoinMaxAttempts = 4
	meetingJoinRetryWait   = 1500 * time.Millisecond
)

// BotJoin joins a live meeting by meeting number (join_type 1), echoing back callID from the invite event when
// supplied, and returns the live meeting_id required by BotEvents, MeetingGet, RealtimeEndpoint and BotLeave.
// Code 121005 (transient invite-to-join race) is retried up to 4 attempts, 1.5s apart; other errors fail fast.
func (c *Client) BotJoin(ctx context.Context, meetingNo, callID string) (string, error) {
	meetingNo = strings.TrimSpace(meetingNo)
	if meetingNo == "" {
		return "", errors.New("feishu bot join: meeting_no is required")
	}
	in := map[string]any{
		"join_identify": map[string]string{"meeting_no": meetingNo},
		"join_type":     1,
	}
	if cid := strings.TrimSpace(callID); cid != "" {
		in["call_id"] = cid
	}
	var lastErr error
	for attempt := 1; attempt <= meetingJoinMaxAttempts; attempt++ {
		var out struct {
			MeetingID string `json:"meeting_id"`
			ID        string `json:"id"`
			Meeting   struct {
				ID string `json:"id"`
			} `json:"meeting"`
		}
		err := c.call(ctx, "bot join", http.MethodPost, "/open-apis/vc/v1/bots/join", in, &out)
		if err == nil {
			id := firstNonEmptyString(out.MeetingID, out.Meeting.ID, out.ID)
			if id == "" {
				return "", errors.New("feishu bot join: response did not contain meeting_id")
			}
			return id, nil
		}
		lastErr = err
		if errorCode(err) == codeMeetingNotExist && attempt < meetingJoinMaxAttempts {
			if sleepErr := callSleep(ctx, meetingJoinRetryWait); sleepErr != nil {
				return "", sleepErr
			}
			continue
		}
		return "", err
	}
	return "", lastErr
}

// BotLeave removes the bot from a meeting. Codes 131006 (meeting not found / already ended) and 121104 (bot not in
// meeting) are treated as benign success.
func (c *Client) BotLeave(ctx context.Context, meetingID string) error {
	meetingID = strings.TrimSpace(meetingID)
	if meetingID == "" {
		return errors.New("feishu bot leave: meeting_id is required")
	}
	err := c.call(ctx, "bot leave", http.MethodPost, "/open-apis/vc/v1/bots/leave", map[string]string{"meeting_id": meetingID}, nil)
	if err == nil {
		return nil
	}
	if isBenignLeaveError(err) {
		return nil
	}
	return err
}

func isBenignLeaveError(err error) bool {
	switch errorCode(err) {
	case codeMeetingNotFound, codeBotNotInMeeting:
		return true
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	msg := strings.ToLower(apiErr.Msg)
	return strings.Contains(msg, "not in meeting") ||
		(strings.Contains(msg, "meeting") && (strings.Contains(msg, "not found") || strings.Contains(msg, "ended"))) ||
		(strings.Contains(msg, "not") && strings.Contains(msg, "participant")) ||
		strings.Contains(apiErr.Msg, "已结束") // i18n-ignore: third-party Feishu error text
}

// BotEvents polls one page of in-meeting events from GET /open-apis/vc/v1/bots/events.
// It accepts both the top-level event_type shape seen live and the documented payload.activity_event_type shape.
// When Feishu reports code 20001 or "meeting has ended", it returns an error matching larkmeetingwire.ErrMeetingEnded.
func (c *Client) BotEvents(ctx context.Context, meetingID, pageToken string, pageSize int) (larkmeetingwire.EventsPage, error) {
	meetingID = strings.TrimSpace(meetingID)
	if meetingID == "" {
		return larkmeetingwire.EventsPage{}, errors.New("feishu bot events: meeting_id is required")
	}
	q := url.Values{"meeting_id": {meetingID}}
	if tok := strings.TrimSpace(pageToken); tok != "" {
		q.Set("page_token", tok)
	}
	if pageSize > 0 {
		q.Set("page_size", strconv.Itoa(pageSize))
	}
	var raw json.RawMessage
	err := c.call(ctx, "bot events", http.MethodGet, "/open-apis/vc/v1/bots/events?"+q.Encode(), nil, &raw)
	if err != nil {
		if isMeetingEndedAPIError(err) {
			return larkmeetingwire.EventsPage{Ended: true}, fmt.Errorf("%w: %w", larkmeetingwire.ErrMeetingEnded, err)
		}
		return larkmeetingwire.EventsPage{}, err
	}
	return parseMeetingEventsPage(raw)
}

func isMeetingEndedAPIError(err error) bool {
	if errorCode(err) == codeMeetingEnded {
		return true
	}
	var apiErr *APIError
	return errors.As(err, &apiErr) && larkmeetingwire.IsMeetingEndedMessage(apiErr.Msg)
}

// MeetingGet reads a meeting's status (3 = ended), topic, and participants from GET /open-apis/vc/v1/meetings/{id}.
func (c *Client) MeetingGet(ctx context.Context, meetingID string) (larkmeetingwire.MeetingInfo, error) {
	meetingID = strings.TrimSpace(meetingID)
	if meetingID == "" {
		return larkmeetingwire.MeetingInfo{}, errors.New("feishu meeting get: meeting_id is required")
	}
	var out struct {
		Meeting *rawMeetingDetail `json:"meeting"`
		rawMeetingDetail
	}
	path := "/open-apis/vc/v1/meetings/" + url.PathEscape(meetingID) + "?with_participants=true&user_id_type=open_id"
	if err := c.call(ctx, "meeting get", http.MethodGet, path, nil, &out); err != nil {
		return larkmeetingwire.MeetingInfo{}, err
	}
	d := out.rawMeetingDetail
	if out.Meeting != nil {
		d = *out.Meeting
		if len(d.Participants) == 0 && len(out.rawMeetingDetail.Participants) > 0 {
			d.Participants = out.rawMeetingDetail.Participants
		}
		if d.ParticipantCount.Int64() == 0 && out.rawMeetingDetail.ParticipantCount.Int64() > 0 {
			d.ParticipantCount = out.rawMeetingDetail.ParticipantCount
		}
	}
	participants := make([]larkmeetingwire.MeetingParticipant, 0, len(d.Participants))
	for _, p := range d.Participants {
		name := firstNonEmptyString(p.UserName, p.Name)
		oid := p.openID()
		if name == "" && oid == "" {
			continue
		}
		participants = append(participants, larkmeetingwire.MeetingParticipant{
			UserName:  name,
			OpenID:    larkmeetingwire.OpenID(oid),
			UserType:  int(p.UserType.Int64()),
			Status:    larkmeetingwire.ParticipantStatus(p.Status.Int64()),
			JoinTime:  firstNonZeroInt64(p.JoinTime.Int64(), p.FirstJoinTime.Int64()),
			LeaveTime: firstNonZeroInt64(p.LeaveTime.Int64(), p.FinalLeaveTime.Int64()),
		})
	}
	return larkmeetingwire.MeetingInfo{
		MeetingID:        larkmeetingwire.MeetingID(firstNonEmptyString(d.ID, d.MeetingID, meetingID)),
		MeetingNo:        strings.TrimSpace(d.MeetingNo),
		Topic:            strings.TrimSpace(d.Topic),
		Status:           larkmeetingwire.MeetingStatus(d.Status.Int64()),
		StartTime:        d.StartTime.Int64(),
		EndTime:          d.EndTime.Int64(),
		ParticipantCount: int(d.ParticipantCount.Int64()),
		Participants:     participants,
	}, nil
}

// RealtimeEndpoint fetches the pre-authenticated realtime WebSocket endpoint for a live meeting from
// GET /open-apis/vc/v1/realtime/endpoint. The returned RealtimeEndpoint redacts itself when formatted or marshaled;
// callers must never log WebSocketURL().
func (c *Client) RealtimeEndpoint(ctx context.Context, meetingID string) (larkmeetingwire.RealtimeEndpoint, error) {
	meetingID = strings.TrimSpace(meetingID)
	if meetingID == "" {
		return larkmeetingwire.RealtimeEndpoint{}, errors.New("feishu realtime endpoint: meeting_id is required")
	}
	return c.realtimeEndpoint(ctx, meetingID, c.tenantToken, true)
}

// RealtimeEndpointAsUser is RealtimeEndpoint asked as a user (the owner, through their user access token) instead of
// as the app: Feishu refuses some meetings' live audio to the app's identity (121005) that it opens to a person who
// may see the meeting. A refused user token is not refreshed here: the error carries its code (botcard.TokenGone),
// and the caller asks its grant for a fresh token. Neither the token nor the URL is ever in an error.
func (c *Client) RealtimeEndpointAsUser(ctx context.Context, meetingID, userToken string) (larkmeetingwire.RealtimeEndpoint, error) {
	meetingID, userToken = strings.TrimSpace(meetingID), strings.TrimSpace(userToken)
	if meetingID == "" {
		return larkmeetingwire.RealtimeEndpoint{}, errors.New("feishu realtime endpoint: meeting_id is required")
	}
	if userToken == "" {
		return larkmeetingwire.RealtimeEndpoint{}, errors.New("feishu realtime endpoint: a user token is required")
	}
	return c.realtimeEndpoint(ctx, meetingID, func(context.Context, bool) (string, error) { return userToken, nil }, false)
}

func (c *Client) realtimeEndpoint(ctx context.Context, meetingID string, token func(context.Context, bool) (string, error), refreshable bool) (larkmeetingwire.RealtimeEndpoint, error) {
	var rawData json.RawMessage
	path := "/open-apis/vc/v1/realtime/endpoint?meeting_id=" + url.QueryEscape(meetingID)
	if err := c.callBodyAs(ctx, token, refreshable, "realtime endpoint", http.MethodGet, path, nil, "", &rawData, true); err != nil {
		return larkmeetingwire.RealtimeEndpoint{}, err
	}
	var out struct {
		WebsocketURL      string `json:"websocket_url"`
		WebsocketURLCamel string `json:"websocketUrl"`
		WSURL             string `json:"ws_url"`
		URL               string `json:"url"`
	}
	if len(rawData) > 0 && string(rawData) != "null" {
		if err := json.Unmarshal(rawData, &out); err != nil {
			return larkmeetingwire.RealtimeEndpoint{}, err
		}
	}
	wsURL := firstNonEmptyString(out.WebsocketURL, out.WebsocketURLCamel, out.WSURL, out.URL)
	if wsURL == "" {
		return larkmeetingwire.RealtimeEndpoint{}, NewMissingRealtimeEndpointError(botcodec.SafeTopLevelKeys(rawData))
	}
	return larkmeetingwire.NewRealtimeEndpoint(wsURL), nil
}

type rawMeetingDetail struct {
	ID               string                  `json:"id"`
	MeetingID        string                  `json:"meeting_id"`
	MeetingNo        string                  `json:"meeting_no"`
	Topic            string                  `json:"topic"`
	Status           flexInt64               `json:"status"`
	StartTime        flexInt64               `json:"start_time"`
	EndTime          flexInt64               `json:"end_time"`
	ParticipantCount flexInt64               `json:"participant_count"`
	Participants     []rawMeetingParticipant `json:"participants"`
}

type rawMeetingParticipant struct {
	ID             flexID    `json:"id"`
	OpenID         string    `json:"open_id"`
	UserName       string    `json:"user_name"`
	Name           string    `json:"name"`
	UserType       flexInt64 `json:"user_type"`
	Status         flexInt64 `json:"status"`
	JoinTime       flexInt64 `json:"join_time"`
	FirstJoinTime  flexInt64 `json:"first_join_time"`
	LeaveTime      flexInt64 `json:"leave_time"`
	FinalLeaveTime flexInt64 `json:"final_leave_time"`
}

func (p rawMeetingParticipant) openID() string {
	return firstNonEmptyString(p.ID.String(), p.OpenID)
}

type rawMeetingUser struct {
	ID       flexID `json:"id"`
	OpenID   string `json:"open_id"`
	UserName string `json:"user_name"`
	Name     string `json:"name"`
}

func (u rawMeetingUser) openID() string {
	return firstNonEmptyString(u.ID.String(), u.OpenID)
}

type rawMeetingEventPayload struct {
	ActivityEventType      string `json:"activity_event_type"`
	TranscriptReceivedItem []struct {
		Speaker     rawMeetingUser `json:"speaker"`
		Text        string         `json:"text"`
		StartTimeMs flexInt64      `json:"start_time_ms"`
		EndTimeMs   flexInt64      `json:"end_time_ms"`
		SentenceID  string         `json:"sentence_id"`
	} `json:"transcript_received_items"`
	ChatReceivedItems []struct {
		Sender      rawMeetingUser              `json:"sender"`
		Operator    rawMeetingUser              `json:"operator"`
		Text        string                      `json:"text"`
		Content     string                      `json:"content"`
		Time        flexInt64                   `json:"time"`
		TimeMs      flexInt64                   `json:"time_ms"`
		CreateTime  flexInt64                   `json:"create_time"`
		MsgID       string                      `json:"msg_id"`
		MessageID   string                      `json:"message_id"`
		ItemID      larkmeetingwire.MessageID   `json:"item_id"`
		MessageType flexString                  `json:"message_type"`
		MsgType     flexString                  `json:"msg_type"`
		ImageKey    larkmeetingwire.ResourceKey `json:"image_key"`
		FileKey     larkmeetingwire.ResourceKey `json:"file_key"`
		FileName    string                      `json:"file_name"`
		URL         string                      `json:"url"`
	} `json:"chat_received_items"`
	MagicShareStartedItems []rawMagicShareItem          `json:"magic_share_started_items"`
	MagicShareEndedItems   []rawMagicShareItem          `json:"magic_share_ended_items"`
	ParticipantJoinedItems []rawParticipantActivityItem `json:"participant_joined_items"`
	ParticipantLeftItems   []rawParticipantActivityItem `json:"participant_left_items"`
}

type rawMagicShareItem struct {
	ShareID    string                     `json:"share_id"`
	Title      string                     `json:"title"`
	URL        string                     `json:"url"`
	ObjType    larkmeetingwire.DocObjType `json:"obj_type"`
	FileToken  larkmeetingwire.DocToken   `json:"file_token"`
	Sharer     rawMeetingUser             `json:"sharer"`
	Operator   rawMeetingUser             `json:"operator"`
	User       rawMeetingUser             `json:"user"`
	StartTime  flexInt64                  `json:"start_time"`
	EndTime    flexInt64                  `json:"end_time"`
	CreateTime flexInt64                  `json:"create_time"`
	Time       flexInt64                  `json:"time"`
	TimeMs     flexInt64                  `json:"time_ms"`
	ShareDoc   struct {
		Title     string                     `json:"title"`
		URL       string                     `json:"url"`
		ObjType   larkmeetingwire.DocObjType `json:"obj_type"`
		Type      larkmeetingwire.DocObjType `json:"type"`
		FileToken larkmeetingwire.DocToken   `json:"file_token"`
		Token     larkmeetingwire.DocToken   `json:"token"`
	} `json:"share_doc"`
}

type rawParticipantActivityItem struct {
	Participant rawMeetingUser `json:"participant"`
	User        rawMeetingUser `json:"user"`
	ID          flexID         `json:"id"`
	UserName    string         `json:"user_name"`
	EventID     string         `json:"event_id"`
	ItemID      string         `json:"item_id"`
	TimeMs      flexInt64      `json:"time_ms"`
	Time        flexInt64      `json:"time"`
	CreateTime  flexInt64      `json:"create_time"`
	JoinTime    flexInt64      `json:"join_time"`
	LeaveTime   flexInt64      `json:"leave_time"`
}

func (p rawMeetingEventPayload) hasItems() bool {
	return len(p.TranscriptReceivedItem) > 0 ||
		len(p.ChatReceivedItems) > 0 ||
		len(p.MagicShareStartedItems) > 0 ||
		len(p.MagicShareEndedItems) > 0 ||
		len(p.ParticipantJoinedItems) > 0 ||
		len(p.ParticipantLeftItems) > 0
}

type rawMeetingEvent struct {
	EventID           string                  `json:"event_id"`
	EventType         string                  `json:"event_type"`
	ActivityEventType string                  `json:"activity_event_type"`
	TimeMs            flexInt64               `json:"time_ms"`
	CreateTime        flexInt64               `json:"create_time"`
	Time              flexInt64               `json:"time"`
	Payload           *rawMeetingEventPayload `json:"payload"`
	rawMeetingEventPayload
}

func parseMeetingEventsPage(raw json.RawMessage) (larkmeetingwire.EventsPage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return larkmeetingwire.EventsPage{}, nil
	}
	var data struct {
		Meeting struct {
			Status flexString `json:"status"`
		} `json:"meeting"`
		Status    flexString        `json:"status"`
		PageToken string            `json:"page_token"`
		HasMore   bool              `json:"has_more"`
		Events    []rawMeetingEvent `json:"events"`
		Items     []rawMeetingEvent `json:"items"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return larkmeetingwire.EventsPage{}, fmt.Errorf("feishu bot events: %w", err)
	}
	events := data.Events
	if len(events) == 0 && len(data.Items) > 0 {
		events = data.Items
	}
	page := larkmeetingwire.EventsPage{
		PageToken: strings.TrimSpace(data.PageToken),
		HasMore:   data.HasMore,
	}
	for _, ev := range events {
		payload := ev.rawMeetingEventPayload
		if ev.Payload != nil && (ev.Payload.hasItems() || ev.Payload.ActivityEventType != "") {
			payload = *ev.Payload
		}
		evType := firstNonEmptyString(payload.ActivityEventType, ev.EventType, ev.ActivityEventType)
		switch evType {
		case "transcript_received":
			for _, it := range payload.TranscriptReceivedItem {
				text := strings.TrimSpace(it.Text)
				if text == "" {
					continue
				}
				page.Transcripts = append(page.Transcripts, larkmeetingwire.TranscriptItem{
					Speaker:       firstNonEmptyString(it.Speaker.UserName, it.Speaker.Name),
					SpeakerOpenID: larkmeetingwire.OpenID(it.Speaker.openID()),
					Text:          text,
					StartTimeMs:   it.StartTimeMs.Int64(),
					EndTimeMs:     it.EndTimeMs.Int64(),
					SentenceID:    larkmeetingwire.SentenceID(strings.TrimSpace(it.SentenceID)),
				})
			}
		case "chat_received":
			for _, it := range payload.ChatReceivedItems {
				msgType := normalizeChatMsgType(it.MessageType.String(), it.MsgType.String())
				if msgType == "reaction" {
					continue
				}
				parsed := parseMeetingChatPayload(firstNonEmptyString(it.Text, it.Content), string(it.ImageKey), string(it.FileKey), it.FileName, it.URL, msgType)
				if parsed.text == "" && parsed.imageKey == "" && parsed.fileKey == "" && len(parsed.links) == 0 {
					continue
				}
				page.Chats = append(page.Chats, larkmeetingwire.ChatItem{
					Sender:       firstNonEmptyString(it.Sender.UserName, it.Sender.Name, it.Operator.UserName, it.Operator.Name),
					SenderOpenID: larkmeetingwire.OpenID(firstNonEmptyString(it.Sender.openID(), it.Operator.openID())),
					MsgType:      parsed.msgType,
					Text:         parsed.text,
					ImageKey:     parsed.imageKey,
					FileKey:      parsed.fileKey,
					FileName:     parsed.fileName,
					Links:        parsed.links,
					TimeMs:       firstNonZeroInt64(it.TimeMs.Int64(), it.CreateTime.Int64(), it.Time.Int64()),
					MessageID:    larkmeetingwire.MessageID(firstNonEmptyString(it.MsgID, it.MessageID, string(it.ItemID))),
				})
			}
		case "magic_share_started":
			for _, it := range payload.MagicShareStartedItems {
				shareURL := firstNonEmptyString(it.ShareDoc.URL, it.URL)
				if shareURL == "" {
					continue
				}
				page.Shares = append(page.Shares, larkmeetingwire.ShareItem{
					Action:         larkmeetingwire.ShareStarted,
					ShareID:        larkmeetingwire.ShareID(strings.TrimSpace(it.ShareID)),
					Title:          firstNonEmptyString(it.ShareDoc.Title, it.Title),
					URL:            shareURL,
					ObjType:        larkmeetingwire.DocObjType(strings.ToLower(firstNonEmptyString(string(it.ShareDoc.ObjType), string(it.ShareDoc.Type), string(it.ObjType)))),
					FileToken:      larkmeetingwire.DocToken(firstNonEmptyString(string(it.ShareDoc.FileToken), string(it.ShareDoc.Token), string(it.FileToken))),
					SharedBy:       firstNonEmptyString(it.Sharer.UserName, it.Sharer.Name, it.Operator.UserName, it.Operator.Name, it.User.UserName, it.User.Name),
					SharedByOpenID: larkmeetingwire.OpenID(firstNonEmptyString(it.Sharer.openID(), it.Operator.openID(), it.User.openID())),
					TimeMs:         firstNonZeroInt64(it.TimeMs.Int64(), it.StartTime.Int64(), it.CreateTime.Int64(), it.Time.Int64()),
				})
			}
		case "magic_share_ended":
			for _, it := range payload.MagicShareEndedItems {
				shareURL := firstNonEmptyString(it.ShareDoc.URL, it.URL)
				shareID := strings.TrimSpace(it.ShareID)
				if shareURL == "" && shareID == "" {
					continue
				}
				page.Shares = append(page.Shares, larkmeetingwire.ShareItem{
					Action:         larkmeetingwire.ShareEnded,
					ShareID:        larkmeetingwire.ShareID(shareID),
					Title:          firstNonEmptyString(it.ShareDoc.Title, it.Title),
					URL:            shareURL,
					ObjType:        larkmeetingwire.DocObjType(strings.ToLower(firstNonEmptyString(string(it.ShareDoc.ObjType), string(it.ShareDoc.Type), string(it.ObjType)))),
					FileToken:      larkmeetingwire.DocToken(firstNonEmptyString(string(it.ShareDoc.FileToken), string(it.ShareDoc.Token), string(it.FileToken))),
					SharedBy:       firstNonEmptyString(it.Sharer.UserName, it.Sharer.Name, it.Operator.UserName, it.Operator.Name, it.User.UserName, it.User.Name),
					SharedByOpenID: larkmeetingwire.OpenID(firstNonEmptyString(it.Sharer.openID(), it.Operator.openID(), it.User.openID())),
					TimeMs:         firstNonZeroInt64(it.TimeMs.Int64(), it.EndTime.Int64(), it.CreateTime.Int64(), it.Time.Int64()),
				})
			}
		case "participant_joined":
			for _, it := range payload.ParticipantJoinedItems {
				name := firstNonEmptyString(it.Participant.UserName, it.Participant.Name, it.User.UserName, it.User.Name, it.UserName)
				oid := firstNonEmptyString(it.Participant.openID(), it.User.openID(), it.ID.String())
				if name == "" && oid == "" {
					continue
				}
				page.Participants = append(page.Participants, larkmeetingwire.ParticipantEvent{
					Action:   larkmeetingwire.ParticipantJoined,
					UserName: name,
					OpenID:   larkmeetingwire.OpenID(oid),
					EventID:  larkmeetingwire.EventID(firstNonEmptyString(it.EventID, it.ItemID, ev.EventID)),
					TimeMs:   firstNonZeroInt64(it.TimeMs.Int64(), it.JoinTime.Int64(), it.CreateTime.Int64(), it.Time.Int64(), ev.TimeMs.Int64(), ev.CreateTime.Int64(), ev.Time.Int64()),
				})
			}
		case "participant_left":
			for _, it := range payload.ParticipantLeftItems {
				name := firstNonEmptyString(it.Participant.UserName, it.Participant.Name, it.User.UserName, it.User.Name, it.UserName)
				oid := firstNonEmptyString(it.Participant.openID(), it.User.openID(), it.ID.String())
				if name == "" && oid == "" {
					continue
				}
				page.Participants = append(page.Participants, larkmeetingwire.ParticipantEvent{
					Action:   larkmeetingwire.ParticipantLeft,
					UserName: name,
					OpenID:   larkmeetingwire.OpenID(oid),
					EventID:  larkmeetingwire.EventID(firstNonEmptyString(it.EventID, it.ItemID, ev.EventID)),
					TimeMs:   firstNonZeroInt64(it.TimeMs.Int64(), it.LeaveTime.Int64(), it.CreateTime.Int64(), it.Time.Int64(), ev.TimeMs.Int64(), ev.CreateTime.Int64(), ev.Time.Int64()),
				})
			}
		case "participant_meeting_ended", "meeting_ended":
			page.Ended = true
		}
	}
	if status := firstNonEmptyString(data.Meeting.Status.String(), data.Status.String()); larkmeetingwire.IsEndedStatus(status) {
		page.Ended = true
	}
	return page, nil
}

type (
	flexInt64  = botcodec.FlexInt64
	flexString = botcodec.FlexString
	flexID     = botcodec.FlexID
)

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func firstNonZeroInt64(values ...int64) int64 {
	for _, v := range values {
		if v != 0 {
			return v
		}
	}
	return 0
}
