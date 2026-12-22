package main

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	defaultToolLimit = 20
	maxToolLimit     = 50
	pageProperties   = `"offset":{"type":"integer","minimum":0,"maximum":20000,"default":0},"limit":{"type":"integer","minimum":1,"maximum":50,"default":20}`
)

var tools = slices.Concat([]wire.ConnectorTool{
	{
		Name: "steam_profile", Description: "Read the configured Steam player's profile, visible presence, and visible owned game count with a Web API key.",
		InputSchema: json.RawMessage(`{"type":"object"}`),
	},
	{
		Name: "steam_recent_games", Description: "Read Steam games played in the last two weeks, recent and lifetime minutes, and the two-week total. Use next_offset to read more.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` + pageProperties + `}}`),
	},
	{
		Name: "steam_library", Description: "List owned Steam games or search by title or AppID. Sort by lifetime playtime, last played, or name. Filter by whether Steam recorded any lifetime playtime. Use next_offset to read more.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` + pageProperties + `,
			"query":{"type":"string","description":"Title or AppID, up to 100 characters."},
			"sort":{"type":"string","enum":["playtime","last_played","name"],"default":"playtime"},
			"play_status":{"type":"string","enum":["all","played","unplayed"],"default":"all"}}}`),
	},
	{
		Name: "steam_achievements", Description: "Read unlocked and total Steam achievements for one AppID, when Steam shares them.",
		InputSchema: json.RawMessage(`{"type":"object","required":["appid"],"properties":{"appid":{"type":"integer","minimum":1,"maximum":4294967295}}}`),
	},
	{
		Name: "steam_wishlist", Description: "Read the visible Steam wishlist with prices and discounts in the selected Store region. Use next_offset to read more. Check prices_checked before interpreting the discount count.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` + pageProperties + `}}`),
	},
	achievementHunterTool,
	gameNewsTool,
	wishlistDealsTool,
	playtimeRecapTool,
	storageStatsTool,
	workspaceReadTool,
}, backlogTools, topicTools)

type listArgs struct {
	Offset int  `json:"offset"`
	Limit  *int `json:"limit"`
}

func (p listArgs) limit() int {
	if p.Limit != nil {
		return *p.Limit
	}
	return defaultToolLimit
}

func (p listArgs) valid() bool {
	return p.Offset >= 0 && p.Offset <= maxGames && p.limit() >= 1 && p.limit() <= maxToolLimit
}

type toolGame struct {
	AppID           uint32        `json:"appid"`
	Name            string        `json:"name,omitempty"`
	Playtime2Weeks  uint32        `json:"playtime_2weeks"`
	PlaytimeForever uint32        `json:"playtime_forever"`
	LastPlayedAt    time.Time     `json:"last_played_at,omitzero"`
	Status          BacklogStatus `json:"status,omitempty"`
	Rating          int           `json:"rating,omitempty"`
}

func gameForTool(g game, rating int) toolGame {
	if rating < 1 || rating > maxBacklogRating {
		rating = 0
	}
	return toolGame{AppID: g.AppID, Name: g.Name, Playtime2Weeks: g.Playtime2Weeks,
		PlaytimeForever: g.PlaytimeForever, LastPlayedAt: g.lastPlayedAt(), Rating: rating}
}

type toolWarning struct {
	Dataset string    `json:"dataset"`
	Code    problem   `json:"code"`
	Message string    `json:"message"`
	Stale   bool      `json:"stale,omitempty"`
	AsOf    time.Time `json:"as_of,omitzero"`
}

func invalid(message string) error {
	return &ext.Error{Code: "invalid", Message: message}
}

func decodeArgs(raw json.RawMessage, dest any) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return true
	}
	if raw[0] != '{' || !json.Valid(raw) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(dest) == nil
}

func appendReadWarning(warnings []toolWarning, dataset string, issue problem, stale bool, at time.Time, t *text) []toolWarning {
	if issue == "" && !stale {
		return warnings
	}
	warning := toolWarning{Dataset: dataset, Code: issue, Stale: stale, Message: t.message(issue, stale)}
	if stale {
		warning.AsOf = at
		if issue == "" {
			warning.Code = "stale_cache"
		}
	}
	return append(warnings, warning)
}

func describeReading[T any](out map[string]any, dataset string, r reading[T], t *text) {
	warnings, _ := out["warnings"].([]toolWarning)
	if warnings = appendReadWarning(warnings, dataset, r.Issue, r.Stale, r.At, t); len(warnings) > 0 {
		out["warnings"] = warnings
	}
}

func setPage[T any](out map[string]any, key string, items []T, p listArgs) []T {
	page := listPage(out, items, p)
	out[key] = page
	return page
}

func listPage[T any](out map[string]any, items []T, p listArgs) []T {
	start := min(len(items), p.Offset)
	end := min(len(items), start+p.limit())
	out["offset"], out["limit"], out["matched_count"] = p.Offset, p.limit(), len(items)
	if end < len(items) {
		out["next_offset"] = end
	}
	return items[start:end]
}

func (a *app) connector(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var call wire.ConnectorCallParams
	if len(params) != 0 && json.Unmarshal(params, &call) != nil {
		return nil, invalid("Invalid Steam connector parameters.")
	}
	if call.Contribution != "" && call.Contribution != extensionID {
		return nil, &ext.Error{Code: wire.ErrorCodeNoContribution, Message: "Unknown Steam connector."}
	}
	switch method {
	case "status":
		return a.status(), nil
	case "tools.list":
		listed := tools
		if a.config.AllowsDiscoveryTools() {
			listed = slices.Concat(listed, discoveryTools(a.config.DiscoveryResultLimit()))
		}
		if a.config.FriendsRadarEnabled {
			listed = slices.Concat(listed, friendsTools)
		}
		return wire.ConnectorTools{Tools: listed}, nil
	case "tools.call":
		return a.callTool(ctx, call)
	case "actions.list":
		return wire.ConnectorTools{Tools: []wire.ConnectorTool{workspaceApplyTool}}, nil
	case "actions.describe":
		return a.workspaceAction(ctx, call, nil)
	case "actions.do":
		var execute wire.ConnectorDoParams
		if json.Unmarshal(params, &execute) != nil || execute.RequestID == "" || execute.ApprovalMode != "" || execute.ApprovalToken != "" {
			return nil, invalid("Expected a host-approved workspace request.")
		}
		return a.workspaceAction(ctx, call, &execute)
	case "inbox.collect":
		return a.collectWishlistInbox(), nil
	default:
		return nil, ext.UnknownMethod("connector")
	}
}

func (a *app) statusVia(t *text) string {
	switch {
	case a.steamData == nil || a.steamData.setup != "":
		return t.statusViaUnconfigured
	case a.steamData.hasKey():
		return t.statusViaWebAPIKey
	default:
		return t.statusViaPublic
	}
}

func (a *app) status() wire.ConnectorStatus {
	// The Hub only lists tools for an OK connector. Public news and Store
	// research remain available while account tools report setup problems.
	t := textFor(a.locale)
	out := wire.ConnectorStatus{State: wire.ConnectorStateOk, Via: a.statusVia(t)}
	if p := a.lastAccount.Load(); p != nil {
		out.LastSync = p.At
		if p.Data != nil {
			out.Account = p.Data.Name
		}
	}
	if _, account, ok := a.collectionScopeLocal(); ok && validSteamID(account) && out.Account == "" {
		out.Account = workspaceAccountLabel(account)
	}
	return out
}

func (d *steamData) toolAccount(ctx context.Context, out map[string]any, t *text) reading[player] {
	p := d.account(ctx, profileTTL, false)
	if p.Stale {
		describeReading(out, "profile", p, t)
	}
	return p
}

func (a *app) callTool(ctx context.Context, call wire.ConnectorCallParams) (wire.ConnectorCallResult, error) {
	name, raw := call.Name, call.Args
	const badPaging = "Use an offset from 0 to 20000 and a limit from 1 to 50."
	switch name {
	case workspaceReadName:
		return encodeSteamTool(a.workspaceRead(ctx, call))
	case topicListTool, topicGetTool, topicContextTool, topicUpsertTool, topicDeleteTool, mahjongTool:
		return encodeTopicTool(a.callTopicTool(name, raw))
	case storageStatsName:
		if !decodeArgs(raw, &struct{}{}) {
			return wire.ConnectorCallResult{}, invalid("steam_storage_stats takes no arguments.")
		}
		return encodeSteamTool(a.storageBreakdown(), nil)
	case achievementHunterName:
		return encodeSteamTool(a.achievementHunter(ctx, raw))
	case gameNewsName:
		return encodeSteamTool(a.gameNews(ctx, raw))
	case wishlistDealsName:
		return encodeSteamTool(a.wishlistDeals(ctx, raw))
	case playtimeRecapName:
		return encodeSteamTool(a.callPlaytimeRecap(ctx, raw))
	case storeTagsTool, storeSearchTool, gameDetailsTool:
		if !a.config.AllowsDiscoveryTools() {
			return wire.ConnectorCallResult{}, &ext.Error{
				Code: string(problemDiscoveryDisabled), Message: textFor(a.locale).message(problemDiscoveryDisabled, false),
			}
		}
		return a.callDiscoveryTool(ctx, name, raw)
	}
	t := textFor(a.locale)
	if (name == friendsRadarTool || name == coopOverlapTool) && !a.config.FriendsRadarEnabled {
		return wire.ConnectorCallResult{}, &ext.Error{Code: string(problemFriendsDisabled), Message: t.message(problemFriendsDisabled, false)}
	}
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	d := a.steamData
	out := map[string]any{"available": false}
	switch name {
	case friendsRadarTool:
		var args friendsRadarArgs
		if !decodeArgs(raw, &args) || !args.valid() {
			return wire.ConnectorCallResult{}, invalid(badPaging)
		}
		d.friendsRadar(ctx, out, t, args)
	case coopOverlapTool:
		var args coopOverlapArgs
		if !decodeArgs(raw, &args) || !args.normalizeSelection() {
			return wire.ConnectorCallResult{}, invalid(t.invalidFriendSelection)
		}
		if !args.valid() {
			return wire.ConnectorCallResult{}, invalid(badPaging)
		}
		d.coopOverlap(ctx, out, t, args)
	case "steam_profile":
		var args struct{}
		if !decodeArgs(raw, &args) {
			return wire.ConnectorCallResult{}, invalid("steam_profile takes no arguments.")
		}
		p := d.account(ctx, presenceTTL, false)
		describeReading(out, "profile", p, t)
		if p.Data != nil {
			profile := *p.Data
			profile.ProfileCountry = nil
			out["available"], out["profile"] = true, profile
			games := d.ownedGames(ctx, p, false)
			describeReading(out, "library", games, t)
			if games.Data != nil {
				out["owned_game_count"] = games.Data.Total
			}
		}
	case "steam_recent_games":
		var args listArgs
		if !decodeArgs(raw, &args) || !args.valid() {
			return wire.ConnectorCallResult{}, invalid(badPaging)
		}
		p := d.toolAccount(ctx, out, t)
		r := d.recentGames(ctx, p, false)
		describeReading(out, "recent_games", r, t)
		if r.Data != nil {
			out["available"], out["playtime_2weeks"], out["truncated"] = true, r.Data.Playtime2Weeks, r.Data.Truncated
			setPage(out, "games", r.Data.Games, args)
		}
	case "steam_library":
		var args struct {
			listArgs
			Query      string `json:"query"`
			Sort       string `json:"sort"`
			PlayStatus string `json:"play_status"`
		}
		if !decodeArgs(raw, &args) || !args.valid() || utf8.RuneCountInString(args.Query) > maxQueryRunes {
			return wire.ConnectorCallResult{}, invalid("Use a query of at most 100 characters and bounded pagination.")
		}
		switch args.Sort {
		case "":
			args.Sort = sortPlaytime
		case sortPlaytime, sortLastPlayed, sortName:
		default:
			return wire.ConnectorCallResult{}, invalid("Sort the library by playtime, last_played, or name.")
		}
		switch args.PlayStatus {
		case "":
			args.PlayStatus = playStatusAll
		case playStatusAll, playStatusPlayed, playStatusUnplayed:
		default:
			return wire.ConnectorCallResult{}, invalid("Use a play_status of all, played, or unplayed.")
		}
		p := d.toolAccount(ctx, out, t)
		r := d.ownedGames(ctx, p, false)
		describeReading(out, "library", r, t)
		if r.Data != nil {
			out["available"], out["owned_game_count"], out["truncated"] = true, r.Data.Total, r.Data.Truncated
			entries, issue := a.backlogEntries(d, p)
			describeReading(out, "backlog", reading[BacklogEntry]{Issue: issue}, t)
			matches := queryLibraryGames(r.Data.Games, args.Query, args.Sort, args.PlayStatus)
			page := listPage(out, matches, args.listArgs)
			games := make([]toolGame, 0, len(page))
			for _, g := range page {
				games = append(games, gameForTool(g, entries[g.AppID].Rating))
			}
			out["games"] = games
		}
	case "steam_achievements":
		var args struct {
			AppID uint32 `json:"appid"`
		}
		if !decodeArgs(raw, &args) || args.AppID == 0 {
			return wire.ConnectorCallResult{}, invalid("Provide a positive integer Steam AppID.")
		}
		p := d.toolAccount(ctx, out, t)
		r := d.achievements(ctx, p, args.AppID, true)
		describeReading(out, "achievements", r, t)
		if r.Data != nil {
			out["available"], out["progress"] = true, r.Data
		}
	case "steam_wishlist":
		var args listArgs
		if !decodeArgs(raw, &args) || !args.valid() {
			return wire.ConnectorCallResult{}, invalid(badPaging)
		}
		p := d.toolAccount(ctx, out, t)
		r, country := d.wishlistWithCountry(ctx, p, t.storeLanguage, false)
		describeReading(out, "wishlist", r, t)
		out["country_code"] = country
		if r.Data != nil {
			out["available"], out["wishlist_count"] = true, r.Data.Total
			out["discounted_count"], out["prices_checked"] = r.Data.Discounted, r.Data.Checked
			out["truncated"] = r.Data.Total > len(r.Data.Items)
			setPage(out, "items", r.Data.Items, args)
		}
	case backlogSummaryTool, backlogMarkTool, tonightPickTool, pickGameTool:
		if err := a.callBacklogTool(ctx, d, t, name, raw, out); err != nil {
			return wire.ConnectorCallResult{}, err
		}
	default:
		return wire.ConnectorCallResult{}, invalid("Unknown Steam tool.")
	}
	return encodeSteamTool(out, nil)
}

func encodeSteamTool(out any, issue error) (wire.ConnectorCallResult, error) {
	if issue != nil {
		return wire.ConnectorCallResult{}, issue
	}
	payload, err := json.Marshal(out)
	if err != nil {
		return wire.ConnectorCallResult{}, &ext.Error{Code: "internal", Message: "Could not encode Steam data."}
	}
	return wire.ConnectorCallResult{Text: string(payload)}, nil
}
