package main

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
)

type problem string

const (
	problemSetup                problem = "not_configured"
	problemInvalidID            problem = "invalid_steam_id"
	problemCountry              problem = "invalid_country_code"
	problemKeyRequired          problem = "api_key_required"
	problemKeyRequiredForVanity problem = "api_key_required_for_vanity"
	problemKey                  problem = "api_key_rejected"
	problemPrivate              problem = "private_profile"
	problemGameDetails          problem = "game_details_unavailable"
	problemAchievements         problem = "achievements_unavailable"
	problemWishlist             problem = "wishlist_unavailable"
	problemRateLimited          problem = "rate_limited"
	problemTimeout              problem = "timeout"
	problemNetwork              problem = "steam_unavailable"
	problemResponse             problem = "unexpected_steam_response"
	problemCanceled             problem = "canceled"

	// HTTP outcomes interpreted at the endpoint that knows what they mean.
	problemDenied  problem = "access_denied"
	problemMissing problem = "not_found"
	problemBadCall problem = "bad_request"
)

func (p problem) temporary() bool {
	switch p {
	case problemRateLimited, problemTimeout, problemNetwork, problemResponse:
		return true
	default:
		return false
	}
}

type player struct {
	SteamID        string  `json:"steam_id"`
	Name           string  `json:"name"`
	Public         bool    `json:"public"`
	State          string  `json:"state"`
	Playing        string  `json:"playing,omitempty"`
	PlayApp        uint32  `json:"playing_appid,omitempty"`
	ProfileCountry *string `json:"loccountrycode,omitempty"`
	AvatarHash     string  `json:"avatar_hash,omitempty"`
}

type game struct {
	AppID           uint32 `json:"appid"`
	Name            string `json:"name,omitempty"`
	Playtime2Weeks  uint32 `json:"playtime_2weeks"`
	PlaytimeForever uint32 `json:"playtime_forever"`
	RtimeLastPlayed int64  `json:"rtime_last_played,omitempty"`
}

func (g game) lastPlayedAt() time.Time {
	if g.RtimeLastPlayed == 0 {
		return time.Time{}
	}
	return time.Unix(g.RtimeLastPlayed, 0).UTC()
}

type gameList struct {
	Games          []game `json:"games"`
	Total          int    `json:"total"`
	Playtime2Weeks uint64 `json:"playtime_2weeks,omitempty"`
	Truncated      bool   `json:"truncated,omitempty"`
}

type achievementProgress struct {
	AppID    uint32 `json:"appid"`
	Game     string `json:"game,omitempty"`
	Unlocked int    `json:"unlocked"`
	Total    int    `json:"total"`
}

type storePrice = market.Price
type wishItem = market.WishItem
type WishlistTarget = market.WishlistTarget
type PriceQuote = market.PriceQuote
type PriceSample = market.PriceSample
type PriceHistory = market.PriceHistory

type wishList struct {
	Items      []wishItem                 `json:"items"`
	Total      int                        `json:"total"`
	Checked    int                        `json:"prices_checked"`
	Discounted int                        `json:"discounted_count"`
	Artwork    map[uint32]appArtwork      `json:"artwork,omitempty"`
	Store      map[uint32]storeBrowseItem `json:"store,omitempty"`
}
