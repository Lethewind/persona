package botmuxhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// capsTTL bounds how long a probed BotMux instance capability record is reused without re-probing, covering an
// in-place upgrade behind a wrapper script whose file stamp stays unchanged.
const (
	capsTTL               = 5 * time.Minute
	turnsPageSize         = 100
	turnsMaxPages         = 20
	turnsMaxBytes         = 8 << 20
	turnsFetchMinInterval = 2 * time.Second
	turnsErrorBackoff     = 15 * time.Second
	turnsUnknownBackoff   = 15 * time.Second
	turnsBGTimeout        = 2 * time.Second
	// The structured turns kept in memory: sessions not read for turnsCacheIdle are dropped (a later read fetches from
	// the start again), at most turnsCacheSessions sessions (least recently used first) and the newest
	// turnsCacheTurns turns of each (older items keep the wrapper decoding). An invalidated entry keeps no turns and is
	// dropped after turnsInvalidGrace, long enough for a watch to repush what it decorated.
	turnsCacheIdle     = 30 * time.Minute
	turnsCacheSessions = 64
	turnsCacheTurns    = 500
	turnsInvalidGrace  = time.Minute
)

var errTurnsTooLarge = fmt.Errorf("botmux: turns response exceeds %d bytes", turnsMaxBytes)

// caps caches what a BotMux dashboard instance supports, keyed by its loopback URL, token, and CLI file stamp. A
// dashboard restart (new URL/token) or CLI upgrade (new stamp) invalidates the cache automatically. ownerUnionID: its
// /api/trigger also takes actorUnionId (never set without ownerActor).
type caps struct {
	known        bool
	turnsAPI     bool
	ownerActor   bool
	ownerUnionID bool
	base         string
	token        string
	stamp        string
	at           time.Time
}

// capsOf is what a 200 answer's capabilities advertise.
func capsOf(capabilities []string) (ownerActor, ownerUnionID bool) {
	ownerActor = slices.Contains(capabilities, transcript.BotmuxCapOwnerActor)
	return ownerActor, ownerActor && slices.Contains(capabilities, transcript.BotmuxCapOwnerUnionID)
}

func (c caps) valid(base, token, stamp string, now time.Time) bool {
	return c.matches(base, token, stamp) && now.Sub(c.at) < capsTTL
}

func (c caps) matches(base, token, stamp string) bool {
	return c.known && c.base == base && c.token == token && c.stamp == stamp
}

// ownerUnechoed records that /api/trigger did not echo actor="owner" for a specific (base, token, stamp). It stays
// sticky across subsequent sessionTurns/probeCaps updates until the instance/stamp changes or the TTL expires.
type ownerUnechoed struct {
	base  string
	token string
	stamp string
	at    time.Time
}

func (u ownerUnechoed) active(base, token, stamp string, now time.Time) bool {
	return !u.at.IsZero() && u.base == base && u.token == token && u.stamp == stamp && now.Sub(u.at) < capsTTL
}

type sessionTurnsCache struct {
	base      string
	token     string
	stamp     string
	cursor    string
	fetchedAt time.Time
	usedAt    time.Time // last read or written (turnsCacheIdle, LRU)
	invalid   bool
	invalidAt time.Time
	turns     []transcript.BotmuxTurn
	byID      map[string]int
	// released: turns held before invalidation, kept only until a refresh compares against them
	// (RefreshSessionTurnsAsync) or turnsInvalidGrace passes.
	released []transcript.BotmuxTurn
}

// invalidateLocked drops the entry's turns, keeping them aside for one repush comparison.
func (c *sessionTurnsCache) invalidateLocked(now time.Time) {
	if c.invalid {
		return
	}
	c.invalid, c.invalidAt = true, now
	c.released, c.turns, c.byID = c.turns, nil, nil
}

// pruneTurnsCacheLocked enforces the cache bounds: idle and long-invalid entries go, then the least recently used
// beyond turnsCacheSessions. keep (the session being read or written) is never evicted for room.
func (h *Host) pruneTurnsCacheLocked(now time.Time, keep string) {
	for id, c := range h.turnsCache {
		if id == keep || h.turnsRefreshing[id] {
			continue
		}
		if now.Sub(c.usedAt) >= turnsCacheIdle || c.invalid && now.Sub(c.invalidAt) >= turnsInvalidGrace {
			delete(h.turnsCache, id)
		}
	}
	for len(h.turnsCache) > turnsCacheSessions {
		oldest := ""
		for id, c := range h.turnsCache {
			if id != keep && (oldest == "" || c.usedAt.Before(h.turnsCache[oldest].usedAt)) {
				oldest = id
			}
		}
		if oldest == "" {
			return
		}
		delete(h.turnsCache, oldest)
	}
}

// trimTurnsLocked keeps the newest turnsCacheTurns turns (they arrive in seq order); older transcript items fall back
// to the wrapper decoding.
func (c *sessionTurnsCache) trimTurnsLocked() {
	drop := len(c.turns) - turnsCacheTurns
	if drop <= 0 {
		return
	}
	c.turns = slices.Clone(c.turns[drop:])
	clear(c.byID)
	for i, turn := range c.turns {
		c.byID[turn.TurnID] = i
	}
}

// ExternalTriggerNotice is why this instance's sends go as the plain external-event trigger, "" while they do not or it
// was not probed: botmux needs an upgrade, or it takes actor "owner" but no BotMux Owner Union ID is set.
func (h *Host) ExternalTriggerNotice() proto.BotmuxExternalTriggerReason {
	st := stamp(h.bin)
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.caps.matches(h.base, h.token, st) {
		return ""
	}
	return h.caps.notice(h.owner)
}

// notice is the external-trigger reason these capabilities give with owner as the BotMux Owner Union ID.
func (c caps) notice(owner proto.BotmuxOwnerUnionID) proto.BotmuxExternalTriggerReason {
	switch {
	case !c.known:
		return ""
	case !c.ownerActor:
		return proto.BotmuxTriggerUpgrade
	case owner == "":
		return proto.BotmuxTriggerOwnerUnset
	}
	return ""
}

// SetOwner is the BotMux Owner Union ID the hub handed (node.configure botmux_owner_union_id), "" for none.
func (h *Host) SetOwner(id proto.BotmuxOwnerUnionID) {
	h.mu.Lock()
	h.owner = id
	h.mu.Unlock()
}

func (h *Host) ownerUnionID() proto.BotmuxOwnerUnionID {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.owner
}

// RefreshCapsAsync probes capabilities in the background when needed.
func (h *Host) RefreshCapsAsync(sessionID string) {
	st := stamp(h.bin)
	now := time.Now()
	h.mu.Lock()
	if h.capsProbing || h.caps.valid(h.base, h.token, st, now) ||
		now.Before(h.capsProbeAfter[sessionID]) || h.turnsRefreshing[sessionID] {
		h.mu.Unlock()
		return
	}
	h.capsProbing = true
	h.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), turnsBGTimeout)
		defer cancel()
		c := h.probeCaps(ctx, sessionID)
		h.mu.Lock()
		defer h.mu.Unlock()
		h.capsProbing = false
		if c.valid(h.base, h.token, st, time.Now()) {
			clear(h.capsProbeAfter)
			return
		}
		if h.capsProbeAfter == nil {
			h.capsProbeAfter = map[string]time.Time{}
		}
		for id, until := range h.capsProbeAfter {
			if !now.Before(until) {
				delete(h.capsProbeAfter, id)
			}
		}
		h.capsProbeAfter[sessionID] = time.Now().Add(turnsUnknownBackoff)
	}()
}

func (h *Host) setCapsLocked(next caps) (noticeChanged bool) {
	if !h.ownerUnechoed.at.IsZero() {
		if h.ownerUnechoed.active(next.base, next.token, next.stamp, next.at) {
			next.ownerActor, next.ownerUnionID = false, false
		} else {
			h.ownerUnechoed = ownerUnechoed{}
		}
	}
	prevNotice := h.caps.notice(h.owner)
	h.caps = next
	if !next.turnsAPI {
		for _, cached := range h.turnsCache {
			if next.matches(cached.base, cached.token, cached.stamp) {
				cached.invalidateLocked(next.at)
			}
		}
	}
	return prevNotice != h.caps.notice(h.owner)
}

func (h *Host) noteOwnerActorUnechoed(base, token, st string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if base != h.base || token != h.token {
		return // the dashboard moved since the send: what that instance did says nothing about the current one
	}
	now := time.Now()
	h.ownerUnechoed = ownerUnechoed{
		base:  base,
		token: token,
		stamp: st,
		at:    now,
	}
	h.setCapsLocked(caps{
		known:    true,
		turnsAPI: h.caps.turnsAPI,
		base:     base,
		token:    token,
		stamp:    st,
		at:       now,
	})
}

// probeCaps checks what this BotMux instance supports using only the read-only GET /api/sessions/:id/turns endpoint.
// Never sends a real message and never retries a write.
func (h *Host) probeCaps(ctx context.Context, sessionID string) caps {
	if sessionID == "" {
		return caps{}
	}
	st := stamp(h.bin)
	now := time.Now()
	base, token, err := h.dashboard(ctx, false)
	if err != nil {
		return caps{}
	}
	lastKnown := func() caps {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.caps.matches(h.base, h.token, st) {
			return h.caps
		}
		return caps{}
	}
	h.mu.Lock()
	if h.caps.valid(base, token, st, now) {
		c := h.caps
		h.mu.Unlock()
		return c
	}
	h.mu.Unlock()

	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			base, token, err = h.dashboard(ctx, true)
			if err != nil {
				return lastKnown()
			}
			h.mu.Lock()
			if h.caps.valid(base, token, st, time.Now()) {
				c := h.caps
				h.mu.Unlock()
				return c
			}
			h.mu.Unlock()
		}
		status, res, errCode, err := h.fetchTurnsPage(ctx, base, token, sessionID, "0", 1)
		if errors.Is(err, errTurnsTooLarge) {
			return lastKnown()
		}
		stale := err != nil || status == http.StatusUnauthorized || status == http.StatusForbidden ||
			(status >= 300 && status < 400)
		if stale && attempt == 0 {
			continue
		}
		if err != nil {
			return lastKnown()
		}
		switch status {
		case http.StatusNotFound:
			// New BotMux returns 404 {"ok":false,"error":"unknown_session"} when the route exists but the session is
			// not currently owned by an online daemon; do not cache that as an old BotMux.
			if errCode == "unknown_session" {
				return lastKnown()
			}
			c := caps{known: true, turnsAPI: false, ownerActor: false, base: base, token: token, stamp: st, at: time.Now()}
			h.mu.Lock()
			if base == h.base && token == h.token {
				h.setCapsLocked(c)
				c = h.caps
			}
			h.mu.Unlock()
			return c
		case http.StatusOK:
			supported := res.OK && res.Schema == transcript.BotmuxTurnsSchema
			c := caps{known: true, turnsAPI: supported, base: base, token: token, stamp: st, at: time.Now()}
			if supported {
				c.ownerActor, c.ownerUnionID = capsOf(res.Capabilities)
			}
			h.mu.Lock()
			if base == h.base && token == h.token {
				h.setCapsLocked(c)
				c = h.caps
			} else if h.ownerUnechoed.active(c.base, c.token, c.stamp, c.at) {
				c.ownerActor, c.ownerUnionID = false, false
			}
			h.mu.Unlock()
			return c
		default:
			if status == http.StatusUnauthorized || status == http.StatusForbidden || (status >= 300 && status < 400) {
				return caps{}
			}
			return lastKnown()
		}
	}
	return caps{}
}

// CachedSessionTurns returns already-cached structured turns for sessionID with no network or CLI calls.
func (h *Host) CachedSessionTurns(sessionID string) []transcript.BotmuxTurn {
	st := stamp(h.bin)
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cachedSessionTurnsLocked(sessionID, st)
}

func (h *Host) cachedSessionTurnsLocked(sessionID, st string) []transcript.BotmuxTurn {
	now := time.Now()
	h.pruneTurnsCacheLocked(now, sessionID)
	sc := h.turnsCache[sessionID]
	if sc != nil && now.Sub(sc.usedAt) >= turnsCacheIdle {
		delete(h.turnsCache, sessionID) // idle too long: a later read starts from the first turn again
		return nil
	}
	if !h.usableTurnsLocked(sc, st) || len(sc.turns) == 0 {
		return nil
	}
	sc.usedAt = now
	return slices.Clone(sc.turns)
}

func (h *Host) usableTurnsLocked(cached *sessionTurnsCache, st string) bool {
	return cached != nil && !cached.invalid &&
		h.caps.matches(h.base, h.token, st) && h.caps.turnsAPI &&
		cached.base == h.base && cached.token == h.token && cached.stamp == st
}

// RefreshSessionTurnsAsync triggers a deduplicated, short-timeout background fetch for sessionID when not within
// recency or error backoff windows. Never blocks the caller.
func (h *Host) RefreshSessionTurnsAsync(parent context.Context, sessionID string, onChange func([]transcript.BotmuxTurn)) {
	if sessionID == "" {
		return
	}
	st := stamp(h.bin)
	now := time.Now()
	h.mu.Lock()
	if h.turnsRefreshing[sessionID] {
		h.mu.Unlock()
		return
	}
	cached := h.turnsCache[sessionID]
	stale := cached != nil && !h.usableTurnsLocked(cached, st)
	if !stale && (now.Before(h.turnsBackoffUntil) || now.Before(h.unknownBackoff[sessionID]) ||
		h.caps.valid(h.base, h.token, st, now) && !h.caps.turnsAPI ||
		cached != nil && now.Sub(cached.fetchedAt) < turnsFetchMinInterval) {
		h.mu.Unlock()
		return
	}
	if h.turnsRefreshing == nil {
		h.turnsRefreshing = map[string]bool{}
	}
	h.turnsRefreshing[sessionID] = true
	var previous []transcript.BotmuxTurn
	if cached != nil {
		if len(cached.turns) > 0 {
			previous = slices.Clone(cached.turns)
		} else if len(cached.released) > 0 {
			previous = cached.released
		}
		if stale {
			delete(h.turnsCache, sessionID)
		}
	}
	h.mu.Unlock()

	go func() {
		defer func() {
			h.mu.Lock()
			delete(h.turnsRefreshing, sessionID)
			h.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(parent, turnsBGTimeout)
		defer cancel()
		h.SessionTurns(ctx, sessionID)
		if current := h.CachedSessionTurns(sessionID); !reflect.DeepEqual(previous, current) {
			onChange(previous)
		}
	}()
}

func (h *Host) backOffTurnsOnError(ctx context.Context, base, token string, err error) {
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return
	}
	h.mu.Lock()
	if base == h.base && token == h.token {
		h.turnsBackoffUntil = time.Now().Add(turnsErrorBackoff)
	}
	h.mu.Unlock()
}

// SessionTurns returns the cached + incrementally fetched structured turns for sessionID.
// Returns (nil, capsChanged) when the BotMux instance does not support the endpoint or cannot be reached.
func (h *Host) SessionTurns(ctx context.Context, sessionID string) ([]transcript.BotmuxTurn, bool) {
	if sessionID == "" {
		return nil, false
	}
	st := stamp(h.bin)
	now := time.Now()
	h.mu.Lock()
	if now.Before(h.turnsBackoffUntil) || now.Before(h.unknownBackoff[sessionID]) {
		cached := h.cachedSessionTurnsLocked(sessionID, st)
		h.mu.Unlock()
		return cached, false
	}
	prevBase, prevToken := h.base, h.token
	h.mu.Unlock()

	base, token, err := h.dashboard(ctx, false)
	if err != nil {
		h.backOffTurnsOnError(ctx, prevBase, prevToken, err)
		return h.CachedSessionTurns(sessionID), false
	}
	h.mu.Lock()
	if h.caps.valid(base, token, st, now) && !h.caps.turnsAPI {
		h.mu.Unlock()
		return nil, false
	}
	cursor := "0"
	if c := h.turnsCache[sessionID]; c != nil && now.Sub(c.usedAt) >= turnsCacheIdle {
		delete(h.turnsCache, sessionID) // idle too long: fetch from the first turn again, not from its old cursor
	}
	if c := h.turnsCache[sessionID]; base == h.base && token == h.token && h.usableTurnsLocked(c, st) {
		if !c.fetchedAt.IsZero() && now.Sub(c.fetchedAt) < turnsFetchMinInterval {
			var cached []transcript.BotmuxTurn
			if len(c.turns) > 0 {
				cached = slices.Clone(c.turns)
			}
			c.usedAt = now
			h.mu.Unlock()
			return cached, false
		}
		if c.cursor != "" {
			cursor = c.cursor
			if seq, err := strconv.ParseInt(cursor, 10, 64); err == nil && seq > 0 {
				cursor = strconv.FormatInt(seq-1, 10)
			}
		}
	}
	h.mu.Unlock()

	refreshed := false
	noticeChanged := false
	for page := 0; page < turnsMaxPages; page++ {
		status, res, errCode, err := h.fetchTurnsPage(ctx, base, token, sessionID, cursor, turnsPageSize)
		// Only refresh the dashboard CLI on explicit auth/redirect responses, never on transport errors.
		authStale := err == nil && (status == http.StatusUnauthorized || status == http.StatusForbidden ||
			(status >= 300 && status < 400))
		if authStale && !refreshed {
			refreshed = true
			prevBase, prevToken := base, token
			base, token, err = h.dashboard(ctx, true)
			if err != nil {
				h.backOffTurnsOnError(ctx, prevBase, prevToken, err)
				break
			}
			cursor = "0"
			page--
			continue
		}
		if err != nil {
			h.backOffTurnsOnError(ctx, base, token, err)
			break
		}
		if status == http.StatusNotFound {
			h.mu.Lock()
			if base != h.base || token != h.token {
				h.mu.Unlock()
				break
			}
			if errCode == "unknown_session" {
				if h.unknownBackoff == nil {
					h.unknownBackoff = map[string]time.Time{}
				}
				h.unknownBackoff[sessionID] = time.Now().Add(turnsUnknownBackoff)
				h.mu.Unlock()
				break
			}
			if h.setCapsLocked(caps{known: true, turnsAPI: false, ownerActor: false, base: base, token: token, stamp: st, at: time.Now()}) {
				noticeChanged = true
			}
			h.mu.Unlock()
			return nil, noticeChanged
		}
		if status != http.StatusOK {
			h.mu.Lock()
			if base == h.base && token == h.token {
				h.turnsBackoffUntil = time.Now().Add(turnsErrorBackoff)
			}
			h.mu.Unlock()
			break
		}
		if !res.OK || res.Schema != transcript.BotmuxTurnsSchema {
			h.mu.Lock()
			if base != h.base || token != h.token {
				h.mu.Unlock()
				break
			}
			if h.setCapsLocked(caps{known: true, turnsAPI: false, ownerActor: false, base: base, token: token, stamp: st, at: time.Now()}) {
				noticeChanged = true
			}
			h.mu.Unlock()
			return nil, noticeChanged
		}

		h.mu.Lock()
		if base != h.base || token != h.token {
			h.mu.Unlock()
			break
		}
		h.turnsBackoffUntil = time.Time{}
		delete(h.unknownBackoff, sessionID)
		ownerActor, ownerUnionID := capsOf(res.Capabilities)
		if h.setCapsLocked(caps{
			known:        true,
			turnsAPI:     true,
			ownerActor:   ownerActor,
			ownerUnionID: ownerUnionID,
			base:         base,
			token:        token,
			stamp:        st,
			at:           time.Now(),
		}) {
			noticeChanged = true
		}
		if h.turnsCache == nil {
			h.turnsCache = map[string]*sessionTurnsCache{}
		}
		sc := h.turnsCache[sessionID]
		if !h.usableTurnsLocked(sc, st) {
			sc = &sessionTurnsCache{
				base:  base,
				token: token,
				stamp: st,
				byID:  map[string]int{},
			}
			h.turnsCache[sessionID] = sc
		}
		for _, turn := range res.Turns {
			if idx, ok := sc.byID[turn.TurnID]; ok {
				sc.turns[idx] = turn
			} else {
				sc.byID[turn.TurnID] = len(sc.turns)
				sc.turns = append(sc.turns, turn)
			}
		}
		sc.trimTurnsLocked()
		if len(res.Turns) > 0 && res.Next != "" {
			sc.cursor = res.Next
		}
		sc.fetchedAt = time.Now()
		sc.usedAt = sc.fetchedAt
		h.pruneTurnsCacheLocked(sc.usedAt, sessionID)
		h.mu.Unlock()

		if len(res.Turns) < turnsPageSize || res.Next == "" || res.Next == cursor {
			break
		}
		cursor = res.Next
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cachedSessionTurnsLocked(sessionID, st), noticeChanged
}

func (h *Host) fetchTurnsPage(
	ctx context.Context, base, token, sessionID, since string, limit int,
) (status int, res transcript.BotmuxTurnsResponse, errCode string, err error) {
	u := fmt.Sprintf("%s/api/sessions/%s/turns?since=%s&limit=%d",
		base, url.PathEscape(sessionID), url.QueryEscape(since), limit)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, res, "", err
	}
	req.AddCookie(&http.Cookie{Name: "botmux_dashboard_token", Value: token})
	resp, err := h.client.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return 0, res, "", fmt.Errorf("botmux: the dashboard does not answer: %w", err)
		}
		return 0, res, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, turnsMaxBytes+1))
	if len(b) > turnsMaxBytes {
		if h.logf != nil {
			h.logf("%v", errTurnsTooLarge)
		}
		return resp.StatusCode, res, "", errTurnsTooLarge
	}
	if err != nil {
		return resp.StatusCode, res, "", err
	}
	if resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(b, &res); err != nil {
			return resp.StatusCode, res, "", err
		}
		return resp.StatusCode, res, "", nil
	}
	var errBody struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(b, &errBody)
	return resp.StatusCode, res, errBody.Error, nil
}
