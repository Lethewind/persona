package main

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const (
	steamIDBase    = 76561197960265728
	defaultCountry = "US"
	keyName        = "steam_api_key"
	defaultCacheMB = 256
	minCacheMB     = 32
	maxCacheMB     = 2048
)

var (
	digits     = regexp.MustCompile(`^[0-9]+$`)
	vanityName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
)

// Init's JSON decoder ignores the retired auth_mode field in saved settings.
type config struct {
	SteamID                   string   `json:"steam_id"`
	CountryCode               string   `json:"country_code"`
	FriendsRadarEnabled       bool     `json:"friends_radar_enabled"`
	WishlistDiscountThreshold int      `json:"wishlist_discount_threshold"`
	WishlistTargetPrices      string   `json:"wishlist_target_prices"`
	WishlistEventTriggers     []string `json:"wishlist_event_triggers"`
	CacheMaxMB                int      `json:"cache_max_mb"`
	TokenConfig
	steamIDIsVanity bool
}

func (c config) cacheLimit() int64 {
	mb := c.CacheMaxMB
	if mb == 0 {
		mb = defaultCacheMB
	}
	return int64(min(max(mb, minCacheMB), maxCacheMB)) << 20
}

func (c config) normalized(key string) (config, problem) {
	c.CountryCode = strings.ToUpper(strings.TrimSpace(c.CountryCode))
	id, vanity, issue := normalizeSteamID(c.SteamID)
	c.SteamID, c.steamIDIsVanity = id, vanity
	if issue != "" {
		return c, issue
	}
	if c.CountryCode != "" && !validCountryCode(c.CountryCode) {
		return c, problemCountry
	}
	switch {
	case vanity && key == "":
		return c, problemKeyRequiredForVanity
	case c.SteamID == key || strings.ContainsAny(key, "\r\n\x00"):
		return c, problemKey
	}
	return c, ""
}

func normalizeSteamID(raw string) (id string, vanity bool, issue problem) {
	raw = strings.TrimSpace(raw)
	switch {
	case raw == "":
		return "", false, problemSetup
	case validSteamID(raw):
		return raw, false, ""
	case vanityName.MatchString(raw) && !digits.MatchString(raw):
		return raw, true, ""
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\\' }) {
		return "", false, problemInvalidID
	}
	host, _, _ := strings.Cut(raw, "/")
	if steamCommunityHost(host) {
		raw = "https://" + raw
	}
	profile, err := url.Parse(raw)
	if err != nil || (profile.Scheme != "https" && profile.Scheme != "http") ||
		profile.User != nil || !steamCommunityHost(profile.Host) {
		return "", false, problemInvalidID
	}
	if _, err := url.QueryUnescape(profile.RawQuery); err != nil {
		return "", false, problemInvalidID
	}
	for segment := range strings.SplitSeq(profile.Path, "/") {
		if segment == "." || segment == ".." {
			return "", false, problemInvalidID
		}
	}

	kind, rest, _ := strings.Cut(strings.TrimPrefix(profile.EscapedPath(), "/"), "/")
	segment, _, _ := strings.Cut(rest, "/")
	// Parse validated the path escapes. Decode the ID within its own path segment.
	value, _ := url.PathUnescape(segment)
	switch {
	case kind == "profiles" && validSteamID(value):
		return value, false, ""
	case kind == "id" && vanityName.MatchString(value):
		return value, true, ""
	default:
		return "", false, problemInvalidID
	}
}

func steamCommunityHost(host string) bool {
	host = strings.ToLower(host)
	return host == "steamcommunity.com" || host == "www.steamcommunity.com"
}

func validSteamID(s string) bool {
	if len(s) != 17 || !digits.MatchString(s) {
		return false
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && n > steamIDBase && n <= steamIDBase+(1<<32)-1
}

func validCountryCode(country string) bool {
	return len(country) == 2 && strings.Contains(isoCountries, " "+country+" ")
}

// ISO 3166-1 alpha-2 assignments, delimited to match complete country codes.
const isoCountries = " AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ " +
	"BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS " +
	"BT BV BW BY BZ CA CC CD CF CG CH CI CK CL CM CN " +
	"CO CR CU CV CW CX CY CZ DE DJ DK DM DO DZ EC EE " +
	"EG EH ER ES ET FI FJ FK FM FO FR GA GB GD GE GF " +
	"GG GH GI GL GM GN GP GQ GR GS GT GU GW GY HK HM " +
	"HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM " +
	"JO JP KE KG KH KI KM KN KP KR KW KY KZ LA LB LC " +
	"LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK " +
	"ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ NA " +
	"NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG " +
	"PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW " +
	"SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS " +
	"ST SV SX SY SZ TC TD TF TG TH TJ TK TL TM TN TO " +
	"TR TT TV TW TZ UA UG UM US UY UZ VA VC VE VG VI " +
	"VN VU WF WS YE YT ZA ZM ZW "
