package program

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	gh "github.com/nwverse/persona/server/extensions/github"
)

func (c *connector) read(ctx context.Context, method, path string, h http.Header, out any) (int, http.Header, error) {
	return c.request(ctx, method, path, h, nil, out)
}

// A replacement credential may retry a read. Writes recheck /user, grants
// and the account epoch immediately before the one external attempt.
func (c *connector) request(ctx context.Context, method, path string, h http.Header, body []byte, out any) (int, http.Header, error) {
	write := method != http.MethodGet
	need := gh.Known
	epoch, bound := gh.BoundEpoch(ctx)
	if write {
		need = gh.Ask
		if !bound {
			epoch, bound = c.current().Epoch(), true
		}
	}
	for retry := false; ; retry = true {
		a, err := gh.Resolve(ctx, retry, need, c.tokenNow, c.identify)
		if err != nil {
			return 0, nil, err
		}
		if bound && epoch != a.Epoch() {
			return 0, nil, gh.ErrAccountChanged
		}
		if write && !c.canWrite(a) {
			return 0, nil, errors.New("GitHub write permission unavailable")
		}
		code, headers, err := c.roundTripFor(ctx, method, path, h, body, out, a.Generation(), a.Token())
		if code != http.StatusUnauthorized {
			if c.current().Generation() != a.Generation() {
				return code, headers, gh.ErrAccountChanged
			}
			return code, headers, err
		}
		_, err = c.reject(ctx, a)
		if write || !a.CanRefresh(err, retry) {
			return code, headers, err
		}
	}
}

func (c *connector) canWrite(a gh.Account) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return a.Known() && a.Generation() == c.acct.Generation() && gh.CanWrite(c.auth.Scopes, c.auth.ScopesKnown)
}

// roundTrip sends one request with tok under the current credential generation and reads its answer.
func (c *connector) roundTrip(ctx context.Context, method, path string, hdr http.Header, body []byte, out any, tok string) (int, http.Header, error) {
	return c.roundTripFor(ctx, method, path, hdr, body, out, c.current().Generation(), tok)
}

// roundTripFor sends one request with tok bound to credential generation gen and reads its answer.
func (c *connector) roundTripFor(ctx context.Context, method, path string, hdr http.Header, body []byte, out any, gen uint64, tok string) (int, http.Header, error) {
	resp, err := c.send(ctx, method, path, hdr, body, tok)
	if err != nil {
		return 0, nil, errors.New("GitHub request failed")
	}
	defer resp.Body.Close()
	code := resp.StatusCode
	if code == http.StatusUnauthorized {
		return code, resp.Header, gh.ErrUnauthorized
	}
	c.noteRateFor(gen, resp.Header)
	limit := int64(8 << 20)
	if _, text := out.(*[]byte); text {
		limit = 32 << 20 // a job's log, of which the end is kept
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, limit))
	switch {
	case code == http.StatusNotModified:
		return code, resp.Header, nil
	case code >= 300:
		detail := http.StatusText(code)
		// Some secondary limits only name the limit in the body. Classify
		// them without exposing the upstream message or any echoed credential.
		if code == http.StatusForbidden {
			var reply struct{ Message string }
			if json.Unmarshal(raw, &reply) == nil {
				message := strings.ToLower(reply.Message)
				if strings.Contains(message, "rate limit") || strings.Contains(message, "abuse detection") {
					detail = "rate limit"
				}
			}
		}
		err := fmt.Errorf("GitHub %s: %d %s", method, code, detail)
		if code == http.StatusTooManyRequests || code == http.StatusForbidden {
			// A secondary limit or the core quota holds for the whole token: whichever read runs into it pauses them all.
			c.notePauseFor(gen, resp.Header, err)
		}
		return code, resp.Header, err
	}
	if readErr != nil {
		return code, resp.Header, errors.New("incomplete GitHub response")
	}
	if text, ok := out.(*[]byte); ok {
		*text = raw
	} else if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return code, resp.Header, fmt.Errorf("GitHub %s %s: %v", method, path, err)
		}
	}
	return code, resp.Header, nil
}

func (c *connector) send(ctx context.Context, method, path string, hdr http.Header, body []byte, tok string) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.api+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	return c.client.Do(req)
}

// clearRateStateLocked drops token-scoped quota and backoff state when credentials or accounts change. c.mu is held.
func (c *connector) clearRateStateLocked() {
	c.rateLow, c.searchLow = false, false
	c.rateReset, c.searchReset, c.pausedUntil, c.backoffUntil = time.Time{}, time.Time{}, time.Time{}, time.Time{}
	c.pauseStep = 0
}

// noteRate records how many requests GitHub still allows, per quota (X-RateLimit-Resource): the hour's core requests
// (an answer without the header counts as core) or the search API's minute. Other quotas (graphql, code_search, ...)
// are not tracked.
func (c *connector) noteRate(h http.Header) {
	c.noteRateFor(c.current().Generation(), h)
}

func (c *connector) noteRateFor(gen uint64, h http.Header) {
	left, err1 := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	limit, err2 := strconv.Atoi(h.Get("X-RateLimit-Limit"))
	if err1 != nil || err2 != nil || limit <= 0 {
		return
	}
	reset, _ := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
	low, until := left*10 < limit, time.Unix(reset, 0)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.acct.Generation() != gen {
		return
	}
	switch h.Get("X-RateLimit-Resource") {
	case "", "core":
		c.rateLow, c.rateReset = low, until
	case "search":
		c.searchLow, c.searchReset = low, until
	}
}

// How long notePause pauses when GitHub names no time: at least a minute, doubling (up to pauseLongest) while the
// limit comes back right after such a pause.
var (
	pauseFirst   = time.Minute
	pauseLongest = time.Hour
)

// notePause records the pause GitHub asks for with a rate limit (429, or 403 with "rate limit", Retry-After or
// X-RateLimit-Remaining 0), as GitHub's docs say: until Retry-After (seconds or an HTTP date); else, with the hour's
// core requests used up (X-RateLimit-Remaining 0), until X-RateLimit-Reset; else for pauseFirst, doubled while the
// limit keeps coming back: within one step of the end of the last pause it chose itself (backoffUntil). A pause
// GitHub named is none of its steps, and answers in between do not end the backoff (a poll's first page is often
// answered before its next read runs into the limit again); only a quiet step does. X-RateLimit-Reset alone says
// nothing: every answer carries the core quota's, a secondary limit's too. Another quota used up (search) is no
// pause: noteRate keeps it apart. It only extends a pause, never shortens one; err is the request's error, h its
// answer's headers.
func (c *connector) notePause(h http.Header, err error) {
	c.notePauseFor(c.current().Generation(), h, err)
}

func (c *connector) notePauseFor(gen uint64, h http.Header, err error) {
	if !gh.RateLimited(h, err) {
		return
	}
	usedUp := h.Get("X-RateLimit-Remaining") == "0"
	if resource := h.Get("X-RateLimit-Resource"); usedUp && resource != "" && resource != "core" && h.Get("Retry-After") == "" {
		return
	}
	now := time.Now()
	var until time.Time
	if delay, ok := parseRetryAfterSeconds(h.Get("Retry-After")); ok {
		until = now.Add(delay)
	} else if date, parseErr := http.ParseTime(h.Get("Retry-After")); parseErr == nil && date.After(now) {
		until = date
	} else if epoch, parseErr := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); parseErr == nil && usedUp && time.Unix(epoch, 0).After(now) {
		until = time.Unix(epoch, 0)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.acct.Generation() != gen {
		return
	}
	if until.IsZero() {
		if now.Before(c.pausedUntil) {
			return // already paused: another read ran into the same limit
		}
		step := pauseFirst
		if c.pauseStep > 0 && now.Before(c.backoffUntil.Add(c.pauseStep)) {
			step = min(2*c.pauseStep, pauseLongest)
		}
		c.pauseStep, c.backoffUntil, until = step, now.Add(step), now.Add(step)
	}
	if until.After(c.pausedUntil) {
		c.pausedUntil = until
	}
}

const maxRetryAfterSeconds = math.MaxInt64 / int64(time.Second)

func parseRetryAfterSeconds(raw string) (time.Duration, bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return 0, false
	}
	secs, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) && !strings.HasPrefix(v, "-") {
			return time.Duration(math.MaxInt64), true
		}
		return 0, false
	}
	if secs <= 0 {
		return 0, false
	}
	if secs > maxRetryAfterSeconds {
		return time.Duration(math.MaxInt64), true
	}
	return time.Duration(secs) * time.Second, true
}

// pauseLeft is how long the pause GitHub asked for still lasts (notePause), zero when there is none.
func (c *connector) pauseLeft() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return max(time.Until(c.pausedUntil), 0)
}

// limitedUntil is when the rate limits stop holding the connector back: the later of a low quota's reset and a
// pause's end, zero when neither holds at now. c.mu is held.
func (c *connector) limitedUntil(now time.Time) time.Time {
	var until time.Time
	if c.rateLow && now.Before(c.rateReset) {
		until = c.rateReset
	}
	if now.Before(c.pausedUntil) && c.pausedUntil.After(until) {
		until = c.pausedUntil
	}
	return until
}

// ratesLow says whether to save requests (only notifications are polled).
func (c *connector) ratesLow() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.limitedUntil(time.Now()).IsZero()
}

// searchQuotaLow says whether the search API's minute is nearly used up.
func (c *connector) searchQuotaLow() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.searchLow && time.Now().Before(c.searchReset)
}

// postForm posts to GitHub's web host (the device flow is not the API's), answers as JSON.
func (c *connector) postForm(ctx context.Context, path string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.web+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		// Transport errors may include the proxy address and credentials.
		return errors.New(c.messages["device_unreachable"])
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusUnauthorized {
		return fmt.Errorf("GitHub %s: %d", path, resp.StatusCode)
	}
	if readErr != nil {
		return errors.New("incomplete GitHub response")
	}
	return json.Unmarshal(raw, out)
}

func validRepo(r string) bool {
	owner, name, ok := strings.Cut(r, "/")
	return ok && repoPart(owner) && repoPart(name) && owner != "." && owner != ".." && name != "." && name != ".."
}

func repoPart(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}
