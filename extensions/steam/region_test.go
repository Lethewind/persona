package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWebStoreCountryFromProfile(t *testing.T) {
	for _, test := range []struct{ name, location, manual, want string }{
		{"auto", `,"loccountrycode":"gb"`, "", "GB"},
		{"omitted", "", "", "US"},
		{"unassigned", `,"loccountrycode":"ZZ"`, "", "US"},
		{"malformed", `,"loccountrycode":123`, "", "US"},
		{"override", `,"loccountrycode":"GB"`, " cn ", "CN"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFakeSteam(t, time.Second)
			f.handle(playerPath, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("steamids") != fixtureID {
					t.Error("player summaries must request the configured SteamID")
				}
				_, _ = fmt.Fprintf(w, `{"response":{"players":[{"steamid":%q,"loccountrycode":"JP"},`+
					`{"steamid":%q,"communityvisibilitystate":3%s}]}}`, fixtureID2, fixtureID, test.location)
			})
			h := startTestHost(t, f, fixtureID, test.manual, t.TempDir())
			for range 2 {
				contains(t, toolAnswer(t, h, "steam_wishlist", "{}"), `"available":true`, `"country_code":"`+test.want+`"`)
			}
			assertHidden(t, toolAnswer(t, h, "steam_profile", "{}"), "loccountrycode")
			if f.hit(playerPath) != 1 {
				t.Fatal("key mode must reuse its player summary for Store country")
			}
		})
	}
}

func TestWebStoreCountryRefreshesOlderProfileSnapshot(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	now, advance := syntheticClock()
	dir := t.TempDir()
	raw, _ := json.Marshal(cacheRecord[player]{
		Scope: fixtureID, At: now(), Data: &player{SteamID: fixtureID, Name: "Cached Pilot", Public: true},
	})
	newCacheDisk(dir, config{}.cacheLimit()).Write("profile.json", 0, raw)
	f.reply(playerPath, http.StatusServiceUnavailable, "")
	d := f.data(dir, fixtureID, "", now)
	if got := d.storeCountry(t.Context(), ""); got != "US" {
		t.Errorf("a cold upgrade during an outage should fall back to US, got %s", got)
	}
	if stale := d.account(t.Context(), profileTTL, false); !stale.Stale || stale.Data == nil || stale.Data.Name != "Cached Pilot" {
		t.Fatal("the older snapshot should remain available for presence")
	}
	advance(retryDelay)
	f.reply(playerPath, http.StatusOK, fmt.Sprintf(`{"response":{"players":[{"steamid":%q,"communityvisibilitystate":3,"loccountrycode":"CA"}]}}`, fixtureID))
	if got := d.storeCountry(t.Context(), ""); got != "CA" || f.hit(playerPath) != 2 {
		t.Fatalf("the older snapshot prevented the regional refresh, got %s", got)
	}
}

func TestStoreCountryPartitionsWishlistAndResearchCaches(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	now, advance := syntheticClock()
	f.handle(storeBrowsePath, func(w http.ResponseWriter, r *http.Request) {
		input := fixtureBrowseInput(t, r)
		country := input.Context["country_code"]
		if input.DataRequest["include_basic_info"] == true {
			http.Error(w, "synthetic StoreBrowse outage", http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprintf(w, `{"response":{"store_items":[{"appid":%d,"success":1,"name":%q,"best_purchase_option":{"final_price_in_cents":"399","discount_pct":40}}]}}`, firstApp, "Wishlist "+country)
	})
	f.handle(storeSearchPath, func(w http.ResponseWriter, r *http.Request) {
		country := r.URL.Query().Get("cc")
		writeSyntheticSearch(w, syntheticSearchRow(firstApp, "Search "+country, "", "", "", 0), 1)
	})
	f.handle(appDetailsPath, func(w http.ResponseWriter, r *http.Request) {
		country := r.URL.Query().Get("cc")
		currency := map[string]string{"US": "USD", "GB": "GBP"}[country]
		_, _ = fmt.Fprintf(w, `{"%d":{"success":true,"data":{"steam_appid":%d,"name":%q,"price_overview":{"currency":%q,"final":399}}}}`,
			firstApp, firstApp, "Details "+country, currency)
	})
	f.reply(reviewsAPIPath, http.StatusOK, `{"response":{"total_matching":0}}`)
	a := &app{}
	h := startInboxTestHost(t, f, a, now, t.TempDir(), "en", `"inbox_events_enabled":false`)
	check := func(country, currency string) {
		t.Helper()
		for _, tool := range []struct{ name, args, title string }{
			{"steam_wishlist", "{}", "Wishlist "},
			{storeSearchTool, `{"query":"same query"}`, "Search "},
			{gameDetailsTool, fmt.Sprintf(`{"appid":%d}`, firstApp), "Details "},
		} {
			out := toolAnswer(t, h, tool.name, tool.args)
			contains(t, out, `"available":true`, `"country_code":"`+country+`"`, tool.title+country)
			if tool.name != storeSearchTool {
				contains(t, out, `"currency":"`+currency+`"`)
			}
		}
	}
	check("US", "USD")
	advance(retryDelay)
	f.reply(playerPath, http.StatusOK, fmt.Sprintf(`{"response":{"players":[{"steamid":%q,"communityvisibilitystate":3,"loccountrycode":"GB"}]}}`, fixtureID))
	if p := a.account(t.Context(), profileTTL, true); p.Issue != "" {
		t.Fatal(p.Issue)
	}
	check("GB", "GBP")
	check("GB", "GBP")
	if f.hit(storeSearchPath) != 2 || f.hit(appDetailsPath) != 2 || f.hit(storeBrowsePath) != 4 {
		t.Fatalf("regional data was not isolated and reused. Got %d search, %d legacy details, %d StoreBrowse requests",
			f.hit(storeSearchPath), f.hit(appDetailsPath), f.hit(storeBrowsePath))
	}
	for country, currency := range map[string]string{"US": "USD", "GB": "GBP"} {
		prices, err := a.stores.prices.Histories(fixtureID, country, firstApp)
		if quote := prices[firstApp].Latest; err != nil || quote.Final != 399 || quote.Currency != currency {
			t.Errorf("wishlist history for %s has the wrong quote: %+v", country, quote)
		}
	}
}

func TestAutomaticStoreCountryScopesWishlistInbox(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	now, advance := syntheticClock()
	a := newInboxTestApp(f, t.TempDir(), now, config{TokenConfig: TokenConfig{InboxEventsEnabled: true}})
	games := []inboxFixtureGame{{firstApp, 300, 60, ""}}
	seedInboxWishlist(t, f, games...)
	before, notified := scanTestInbox(t, a, &english)
	if len(before) != 1 || !notified {
		t.Fatal("the first scan should deliver one US price event")
	}
	advance(time.Minute)
	f.reply(playerPath, http.StatusOK, fmt.Sprintf(`{"response":{"players":[{"steamid":%q,"communityvisibilitystate":3,"loccountrycode":"GB"}]}}`, fixtureID))
	f.reply(wishlistPath, http.StatusServiceUnavailable, "")
	if items, changed := scanTestInbox(t, a, &english); len(items) != 0 || changed {
		t.Fatal("a failed GB wishlist read replayed the US queue")
	}
	seedInboxWishlist(t, f, games...)
	after, notified := scanTestInbox(t, a, &english)
	if len(after) != 1 || !notified || after[0].Thread == before[0].Thread {
		t.Fatal("the GB observation reused an alert from the US scope")
	}
	for country, currency := range map[string]string{"US": "USD", "GB": "GBP"} {
		prices, err := a.stores.prices.Histories(fixtureID, country, firstApp)
		if quote := prices[firstApp].Latest; err != nil || quote.Final != 300 || quote.Currency != currency {
			t.Errorf("Inbox wrote the wrong quote for %s: %+v", country, quote)
		}
	}
	out, err := a.callTool(t.Context(), wire.ConnectorCallParams{Name: wishlistDealsName})
	if err != nil {
		t.Fatal(err)
	}
	contains(t, out.Text, `"country_code":"GB"`, `"currency":"GBP"`)
	if strings.Contains(out.Text, `"currency":"USD"`) {
		t.Error("the on-demand tool joined a quote from the other region")
	}
}
