package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	apiHost   = "api.steampowered.com"
	storeHost = "store.steampowered.com"
	apiBase   = "https://" + apiHost
	storeBase = "https://" + storeHost

	vanityPath       = "/ISteamUser/ResolveVanityURL/v1/"
	playerPath       = "/ISteamUser/GetPlayerSummaries/v2/"
	ownedPath        = "/IPlayerService/GetOwnedGames/v1/"
	recentPath       = "/IPlayerService/GetRecentlyPlayedGames/v1/"
	achievementsPath = "/ISteamUserStats/GetPlayerAchievements/v1/"
	wishlistPath     = "/IWishlistService/GetWishlist/v1/"
	storeBrowsePath  = "/IStoreBrowseService/GetItems/v1/"
	appDetailsPath   = "/api/appdetails"

	maxAPIBytes = 16 << 20
	maxGames    = 20_000
	nameRunes   = 120

	// Allow cold connections through slow proxies before falling back to cached data.
	apiReadTimeout   = 8 * time.Second
	storeReadTimeout = 5 * time.Second
)

type steamClient struct {
	http *http.Client
	key  string
}

func steamHTTP(transport http.RoundTripper, timeout time.Duration) *http.Client {
	if transport == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.TLSHandshakeTimeout = 10 * time.Second
		t.ResponseHeaderTimeout = httpTimeout
		t.IdleConnTimeout = 45 * time.Second
		t.HTTP2 = &http.HTTP2Config{
			SendPingTimeout: 6 * time.Second,
			PingTimeout:     3 * time.Second,
		}
		transport = t
	}
	if _, ok := transport.(*steamTransport); !ok {
		transport = &steamTransport{
			base: transport, api: make(chan struct{}, steamConcurrency), store: make(chan struct{}, steamConcurrency),
		}
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		// The credential is a custom header that the default redirect policy could forward.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// One shared client limits concurrent responses per origin, including HTTP/2
// streams and calls made by the background Inbox scan.
type steamTransport struct {
	base       http.RoundTripper
	api, store chan struct{}
}

func (t *steamTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	slots := t.api
	if req.URL.Host == storeHost {
		slots = t.store
	}
	select {
	case slots <- struct{}{}:
	case <-req.Context().Done():
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, req.Context().Err()
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil {
		<-slots
		return resp, err
	}
	resp.Body = &steamResponseBody{ReadCloser: resp.Body, release: sync.OnceFunc(func() { <-slots })}
	return resp, nil
}

func (t *steamTransport) CloseIdleConnections() {
	if base, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		base.CloseIdleConnections()
	}
}

type steamResponseBody struct {
	io.ReadCloser
	release func()
}

func (b *steamResponseBody) Close() error {
	defer b.release()
	return b.ReadCloser.Close()
}

func (c steamClient) get(ctx context.Context, target string, params url.Values, authenticated bool, out any) problem {
	return c.readBoundedJSON(ctx, target, params, authenticated, maxAPIBytes, out)
}

func (c steamClient) readBoundedJSON(ctx context.Context, target string, params url.Values, authenticated bool, maxBytes int64, out any) (issue problem) {
	timeout := apiReadTimeout
	if strings.HasPrefix(target, storeBase+"/") {
		timeout = storeReadTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil || req.URL.Scheme != "https" || req.URL.User != nil ||
		(req.URL.Host != apiHost && req.URL.Host != storeHost) || params.Has("key") {
		return problemResponse
	}
	req.URL.RawQuery = params.Encode()
	req.Header.Set("Accept", "application/json")
	if authenticated {
		if req.URL.Host != apiHost {
			return problemResponse
		}
		if c.key == "" {
			return problemKeyRequired
		}
		req.Header.Set("X-WebAPI-Key", c.key)
	}
	defer c.closeIdleOnTimeout(&issue)
	resp, err := c.http.Do(req)
	if err != nil {
		return sanitizeError(err)
	}
	defer resp.Body.Close()
	if p := httpProblem(resp.StatusCode); p != "" {
		return p
	}
	if resp.ContentLength > maxBytes {
		return problemResponse
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return sanitizeError(err)
	}
	if int64(len(raw)) > maxBytes || json.Unmarshal(raw, out) != nil {
		return problemResponse
	}
	return ""
}

func (c steamClient) closeIdleOnTimeout(issue *problem) {
	if *issue == problemTimeout {
		c.http.CloseIdleConnections()
	}
}

func httpProblem(status int) problem {
	switch status {
	case http.StatusOK:
		return ""
	case http.StatusTooManyRequests:
		return problemRateLimited
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return problemTimeout
	case http.StatusUnauthorized, http.StatusForbidden:
		return problemDenied
	case http.StatusNotFound:
		return problemMissing
	case http.StatusBadRequest:
		return problemBadCall
	default:
		if status >= 500 {
			return problemNetwork
		}
		return problemResponse
	}
}

// Never format a transport error. In particular, *url.Error can contain the
// entire credential-bearing URL, and its wrapped error may contain it again.
func sanitizeError(err error) problem {
	var network net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return problemCanceled
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return problemTimeout
	default:
		return problemNetwork
	}
}

func cleanText(s string, maxRunes int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i]
		}
		n++
	}
	return s
}

func (c steamClient) text(s string) string {
	return cleanText(redactCredentials(s, c.key), nameRunes)
}

func redactCredentials(s string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	return s
}

func (c steamClient) resolve(ctx context.Context, name string) (*string, problem) {
	var reply struct {
		Response *struct {
			SteamID string `json:"steamid"`
			Success int    `json:"success"`
		} `json:"response"`
	}
	switch p := c.get(ctx, apiBase+vanityPath, url.Values{"vanityurl": {name}}, true, &reply); p {
	case "":
	case problemDenied:
		return nil, problemKey
	case problemBadCall, problemMissing:
		return nil, problemInvalidID
	default:
		return nil, p
	}
	if reply.Response == nil {
		return nil, problemResponse
	}
	if reply.Response.Success != 1 || !validSteamID(reply.Response.SteamID) {
		return nil, problemInvalidID
	}
	return &reply.Response.SteamID, ""
}

func (c steamClient) profile(ctx context.Context, id string) (*player, problem) {
	var reply struct {
		Response *struct {
			Players []struct {
				SteamID      string          `json:"steamid"`
				Name         string          `json:"personaname"`
				Visibility   int             `json:"communityvisibilitystate"`
				State        int             `json:"personastate"`
				Game         string          `json:"gameextrainfo"`
				GameID       string          `json:"gameid"`
				Country      json.RawMessage `json:"loccountrycode"`
				AvatarFull   string          `json:"avatarfull"`
				AvatarMedium string          `json:"avatarmedium"`
			} `json:"players"`
		} `json:"response"`
	}
	switch p := c.get(ctx, apiBase+playerPath, url.Values{"steamids": {id}}, true, &reply); p {
	case "":
	case problemDenied:
		return nil, problemKey
	case problemBadCall, problemMissing:
		return nil, problemInvalidID
	default:
		return nil, p
	}
	if reply.Response == nil || reply.Response.Players == nil {
		return nil, problemResponse
	}
	for _, item := range reply.Response.Players {
		if item.SteamID != id {
			continue
		}
		country := ""
		p := &player{
			SteamID:        id,
			Name:           c.text(item.Name),
			Public:         item.Visibility == 3,
			State:          "unknown",
			ProfileCountry: &country,
			AvatarHash:     parseAvatarURL(item.AvatarFull, item.AvatarMedium),
		}
		if p.Public {
			country = apiCountryCode(item.Country)
			c.setPresence(p, &item.State, item.GameID, item.Game)
		}
		return p, ""
	}
	return nil, problemInvalidID
}

func (c steamClient) setPresence(p *player, state *int, gameID, name string) {
	states := [...]string{"offline", "online", "busy", "away", "snooze", "looking_to_trade", "looking_to_play", "invisible"}
	if state != nil && *state >= 0 && *state < len(states) {
		p.State = states[*state]
	}
	if appID, err := strconv.ParseUint(gameID, 10, 32); err == nil {
		p.PlayApp = uint32(appID)
	}
	p.Playing = c.text(name)
}

func (c steamClient) games(ctx context.Context, id string, recent bool) (*gameList, problem) {
	path := ownedPath
	params := url.Values{"steamid": {id}}
	if recent {
		path = recentPath
	} else {
		params.Set("include_appinfo", "1")
		params.Set("include_played_free_games", "1")
	}
	// GetOwnedGames includes rtime_last_played in each game when Steam records it.
	var reply struct {
		Response *struct {
			GameCount  *int   `json:"game_count"`
			TotalCount *int   `json:"total_count"`
			Games      []game `json:"games"`
		} `json:"response"`
	}
	switch p := c.get(ctx, apiBase+path, params, true, &reply); p {
	case "":
	case problemDenied, problemMissing:
		return nil, problemGameDetails
	default:
		return nil, p
	}
	if reply.Response == nil {
		return nil, problemResponse
	}
	r := reply.Response
	count := r.GameCount
	if recent {
		count = r.TotalCount
	}
	if count == nil && r.Games == nil {
		return nil, problemGameDetails
	}
	if count != nil && *count < 0 {
		return nil, problemResponse
	}
	list := &gameList{Games: make([]game, 0, min(len(r.Games), maxGames))}
	seen := make(map[uint32]struct{}, len(r.Games))
	for _, g := range r.Games {
		if _, ok := seen[g.AppID]; g.AppID == 0 || ok {
			continue
		}
		seen[g.AppID] = struct{}{}
		if recent {
			list.Playtime2Weeks += uint64(g.Playtime2Weeks)
		}
		if len(list.Games) < maxGames {
			g.Name = c.text(g.Name)
			list.Games = append(list.Games, g)
		}
	}
	list.Total = len(seen)
	if count != nil {
		list.Total = max(list.Total, *count)
	}
	list.Truncated = list.Total > len(list.Games)
	if recent {
		slices.SortFunc(list.Games, compareRecent)
	}
	return list, ""
}

func (c steamClient) achievements(ctx context.Context, id string, appID uint32) (*achievementProgress, problem) {
	ps, issue := c.legacyPlayerAchievements(ctx, id, appID)
	if issue != "" {
		return nil, issue
	}
	return ps.progress(appID), ""
}

func appIDText(id uint32) string { return strconv.FormatUint(uint64(id), 10) }

func storeLink(id uint32) string { return storeBase + "/app/" + appIDText(id) + "/" }

func communityLink(id uint32) string { return "https://steamcommunity.com/app/" + appIDText(id) + "/" }
