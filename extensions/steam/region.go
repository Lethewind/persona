package main

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

const countryLookupBudget = 2500 * time.Millisecond

// Resolve an account's country within the caller's Steam read budget. An ID
// from an existing account read lets Web API key mode reuse that profile.
func (d *steamData) storeCountry(ctx context.Context, id string) string {
	if country := d.config.CountryCode; validCountryCode(country) {
		return country
	}
	if d.keyReadIssue() != "" {
		return defaultCountry
	}

	ctx, cancel := context.WithTimeout(ctx, countryLookupBudget)
	defer cancel()

	var profile reading[player]
	if id == "" {
		profile = d.account(ctx, profileTTL, false)
	} else {
		profile = d.readPlayer(ctx, id, profileTTL, false)
	}
	if p := profile.Data; p != nil && p.Public && p.ProfileCountry != nil && validCountryCode(*p.ProfileCountry) {
		return *p.ProfileCountry
	}
	return defaultCountry
}

func apiCountryCode(raw json.RawMessage) string {
	var country string
	if json.Unmarshal(raw, &country) == nil {
		country = strings.ToUpper(strings.TrimSpace(country))
		if validCountryCode(country) {
			return country
		}
	}
	return ""
}
