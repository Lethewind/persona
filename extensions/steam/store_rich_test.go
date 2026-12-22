package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRichStorePageLoadsDetailsAndReviewsInParallel(t *testing.T) {
	f := newFakeSteam(t, 3*time.Second)
	id := appIDText(firstApp)
	detailsStarted, reviewsStarted := make(chan struct{}), make(chan struct{})
	reviewPath := appReviewsPath + id
	screenshot := artworkPrefix(firstApp) + "hash/ss_first.600x338.jpg"
	f.handle(appDetailsPath, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("appids") != id || q.Get("cc") != "HK" || q.Get("l") != "tchinese" || q.Has("filters") {
			t.Error("incorrect request for full appdetails")
		}
		close(detailsStarted)
		select {
		case <-reviewsStarted:
		case <-r.Context().Done():
			return
		}
		fmt.Fprintf(w, `{%q:{"success":true,"data":{
			"steam_appid":%s,"name":"Fixture Game","short_description":"An <b>arcade</b> adventure.",
			"about_the_game":"<p>Visible &amp; clear.</p><script>hidden</script><p>Second &lt;em&gt; paragraph.</p>",
			"developers":["Studio A"],"publishers":["Studio B"],"release_date":{"coming_soon":true,"date":"Soon"},
			"platforms":{"windows":true,"mac":true,"linux":true},"supported_languages":"English<strong>*</strong>, 日本語",
			"pc_requirements":{"minimum":"<strong>OS:</strong> Linux<br>8 GB RAM","recommended":"<ul><li>16 GB RAM</li></ul>"},
			"categories":[{"id":2,"description":"Single-player"},{"id":38,"description":"Online Co-op"}],
			"genres":[{"id":"4","description":"Action"}],"dlc":[10,0,20,10],
			"price_overview":{"currency":"HKD","initial":10000,"final":5000,"discount_percent":50,"final_formatted":"HK$ 50.00"},
			"screenshots":[{"path_thumbnail":%q},{"path_full":%q},{"path_full":%q},{"path_full":%q},
				{"path_full":%q},{"path_full":%q},{"path_full":%q},{"path_full":%q},{"path_full":%q},{"path_full":%q}]
		}}}`, id, id, "https://shared.akamai.steamstatic.com/"+screenshot+"?t=1",
			"https://example.invalid/"+artworkPrefix(firstApp)+"ss_fake.jpg",
			assetCDNBase+"/"+artworkPrefix(secondApp)+"ss_wrong_app.jpg",
			assetCDNBase+"/"+screenshot, assetCDNBase+"/"+artworkPrefix(firstApp)+"ss_second.jpg",
			assetCDNBase+"/"+artworkPrefix(firstApp)+"ss_third.jpg", assetCDNBase+"/"+artworkPrefix(firstApp)+"ss_fourth.jpg",
			assetCDNBase+"/"+artworkPrefix(firstApp)+"ss_fifth.jpg", assetCDNBase+"/"+artworkPrefix(firstApp)+"ss_sixth.jpg",
			assetCDNBase+"/"+artworkPrefix(firstApp)+"ss_seventh.jpg")
	})
	f.handle(reviewPath, func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Get("json") != "1" || q.Get("language") != "all" || q.Get("l") != "tchinese" {
			t.Error("incorrect review summary request")
		}
		close(reviewsStarted)
		select {
		case <-detailsStarted:
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, `{"success":1,"query_summary":{"review_score_desc":"Positive","total_positive":80,"total_negative":20,"total_reviews":100}}`)
	})
	f.handle(storeBrowsePath, func(w http.ResponseWriter, r *http.Request) {
		input := fixtureBrowseInput(t, r)
		if len(input.IDs) != 1 || input.IDs[0].AppID != firstApp || input.DataRequest["include_platforms"] != true {
			t.Error("incorrect Steam Deck lookup")
		}
		fmt.Fprintf(w, `{"response":{"store_items":[{"appid":%s,"success":1,"platforms":{"steam_deck_compat_category":3}}]}}`, id)
	})

	dir := t.TempDir()
	now, _ := syntheticClock()
	fixture := &app{}
	startCacheHost(t, fixture, f.http, "", dir, `{}`, now)
	page := fixture.publicStore.fetchRichStorePage(t.Context(), firstApp, " hk ", "zh-HK", false)
	detail := checkCached(t, "rich detail", page.Detail)
	reviews := checkCached(t, "reviews", page.Reviews)
	if detail.AppID != firstApp || detail.Name != "Fixture Game" || detail.ShortDescription != "An arcade adventure." ||
		detail.AboutTheGame != "Visible &amp; clear.\n\nSecond &lt;em&gt; paragraph." ||
		!slices.Equal(detail.Developers, []string{"Studio A"}) || !slices.Equal(detail.Publishers, []string{"Studio B"}) ||
		!detail.ComingSoon || detail.ReleaseDate != "Soon" || detail.IsFree ||
		!slices.Equal(detail.Platforms, []string{"windows", "macos", "linux"}) || !slices.Equal(detail.Genres, []string{"Action"}) ||
		len(detail.Categories) != 2 || detail.Features == nil || !detail.Features.SinglePlayer || !detail.Features.OnlineCoop ||
		detail.SteamDeck != "verified" || detail.SupportedLanguages != "English*, 日本語" ||
		!strings.Contains(detail.PCRequirements.Minimum, "OS: Linux\n8 GB RAM") ||
		!strings.Contains(detail.PCRequirements.Recommended, "16 GB RAM") ||
		detail.DLCCount != 2 || !slices.Equal(detail.DLCs, []uint32{10, 20}) ||
		detail.Price == nil || detail.Price.Currency != "HKD" || detail.Price.Final != 5000 || detail.OriginalUnits != 10000 ||
		detail.Artwork.ScreenshotPaths[0] != screenshot || !strings.HasSuffix(detail.Artwork.ScreenshotPaths[5], "ss_sixth.jpg") {
		t.Fatalf("wrong rich detail: %+v", detail)
	}
	if reviews.ScoreDesc != "Positive" || reviews.TotalPositive != 80 || reviews.TotalNegative != 20 ||
		reviews.TotalReviews != 100 || reviews.PositivePercent != 80 {
		t.Fatalf("wrong review summary: %+v", reviews)
	}
	ref := appScreenshotRef(firstApp, screenshot)
	if target, ok := fixture.images.resolveCandidates(ref); !ok || !slices.Equal(target.urls, []string{assetCDNBase + "/" + screenshot}) {
		t.Fatalf("rich details did not register the screenshot: %q %+v", ref, target)
	}

	fixture.work.Close()
	restarted := &app{}
	startCacheHost(t, restarted, f.http, "", dir, `{}`, now)
	cached := restarted.publicStore.fetchRichStorePage(t.Context(), firstApp, "HK", "tchinese", false)
	checkCached(t, "persisted rich detail", cached.Detail)
	checkCached(t, "persisted reviews", cached.Reviews)
	if f.hit(appDetailsPath) != 1 || f.hit(reviewPath) != 1 || f.hit(storeBrowsePath) != 1 {
		t.Fatal("persisted rich data made another Steam request")
	}
	if usage := restarted.storageBreakdown().Cache[publicCacheGroup]; usage.Items != 2 || usage.Bytes == 0 {
		t.Fatalf("storage stats should include the rich detail and review snapshots: %+v", usage)
	}
}

func TestRichStoreReviewSWRAndRedirect(t *testing.T) {
	f := newFakeSteam(t, 2*time.Second)
	id := appIDText(firstApp)
	reviewPath := appReviewsPath + id
	f.reply(appDetailsPath, http.StatusOK, fmt.Sprintf(`{%q:{"success":true,"data":{"steam_appid":%s,"name":"Cached","pc_requirements":[]}}}`, id, id))
	f.reply(storeBrowsePath, http.StatusOK, `{"response":{"store_items":[]}}`)
	f.reply(reviewPath, http.StatusFound, "")
	f.reply(reviewsAPIPath, http.StatusOK, `{"response":{"query_summary":{"total_positive":7,"total_negative":2,"total_reviews":9},"total_matching":9}}`)

	now, advance := syntheticClock()
	dir := t.TempDir()
	var work cacheWork
	work.init(t.Context(), nil)
	t.Cleanup(work.Close)
	s := newPublicStoreService(f.http, cacheEnv{disk: newCacheDisk(dir, config{}.cacheLimit()), work: &work, now: now})
	initial := s.fetchRichStorePage(t.Context(), firstApp, "US", "english", false)
	checkCached(t, "rich detail", initial.Detail)
	if summary := checkCached(t, "redirect review summary", initial.Reviews); summary.PositivePercent != 77.8 {
		t.Fatalf("fallback review summary: %+v", summary)
	}

	advance(6 * time.Hour)
	reviewStarted, releaseReview := make(chan struct{}), make(chan struct{})
	t.Cleanup(syncClose(releaseReview))
	f.handle(reviewPath, func(w http.ResponseWriter, r *http.Request) {
		close(reviewStarted)
		select {
		case <-releaseReview:
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, `{"success":1,"query_summary":{"total_positive":8,"total_negative":2,"total_reviews":10}}`)
	})
	stale := s.fetchRichStorePage(t.Context(), firstApp, "US", "english", false)
	if !stale.Reviews.Stale || stale.Reviews.Data != initial.Reviews.Data || stale.Detail.Stale {
		t.Fatalf("review and detail TTLs should advance independently: %+v", stale)
	}
	receiveCache(t, reviewStarted)
	close(releaseReview)
	waitForCache(t, func() bool {
		r := s.fetchRichStorePage(t.Context(), firstApp, "US", "english", false).Reviews
		return r.Data != nil && r.Data.TotalReviews == 10 && !r.Stale
	})
	if f.hit(appDetailsPath) != 1 || f.hit(reviewsAPIPath) != 1 {
		t.Fatal("review refresh repeated an independent lookup")
	}

	f.reply(reviewPath, http.StatusServiceUnavailable, "down")
	refreshed := s.fetchRichStorePage(t.Context(), firstApp, "US", "english", true)
	if refreshed.Reviews.Data == nil || !refreshed.Reviews.Stale || refreshed.Reviews.Issue != problemNetwork || refreshed.Detail.Stale ||
		f.hit(appDetailsPath) != 2 || f.hit(reviewPath) != 3 {
		t.Fatalf("explicit refresh should reuse the last reviews on temporary failure: %+v", refreshed)
	}

	advance(24 * time.Hour)
	f.reply(appDetailsPath, http.StatusOK, fmt.Sprintf(`{%q:{"success":true,"data":{"steam_appid":%s,"name":"Updated"}}}`, id, id))
	expired := s.fetchRichStorePage(t.Context(), firstApp, "US", "english", false).Detail
	if !expired.Stale || expired.Data == nil || expired.Data.Name != "Cached" {
		t.Fatalf("detail should serve its stale snapshot after 24 hours: %+v", expired)
	}
	waitForCache(t, func() bool {
		r := s.fetchRichStorePage(t.Context(), firstApp, "US", "english", false).Detail
		return r.Data != nil && r.Data.Name == "Updated" && !r.Stale
	})
}

func TestStoreAboutMarkdownBoundsAndEscapes(t *testing.T) {
	raw := `<p>English &amp; 中文</p><iframe>hidden iframe</iframe><style>hidden style</style><p>![label](https://example.invalid) &lt;script&gt;</p>` + strings.Repeat("长", 10_000)
	got := storeAboutMarkdown(raw)
	if utf8.RuneCountInString(got) > 8_000 || !utf8.ValidString(got) ||
		!strings.HasPrefix(got, "English &amp; 中文\n\n!\\[label\\](https://example.invalid) &lt;script&gt;") ||
		strings.Contains(got, "hidden") {
		t.Fatalf("unexpected cleaned Markdown prefix: %.160s", got)
	}
}

func TestFeaturedCategoriesIncludesNewAndFreeWithOneRequest(t *testing.T) {
	f := newFakeSteam(t, time.Second)
	f.handle(featuredCategoriesPath, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"specials":{"items":[`)
		for i := range 6 {
			fmt.Fprintf(w, `{"id":%d,"name":"Discount","original_price":1000,"final_price":500},`, i+1)
		}
		fmt.Fprint(w, `{"id":7,"name":"Free offer","discounted":true,"discount_percent":100,"original_price":1000,"final_price":0}
		]},"top_sellers":{"items":[{"id":8,"name":"Free game","original_price":0,"final_price":0},
			{"id":7,"name":"Free offer","discounted":true,"original_price":1000,"final_price":0}]},
		"coming_soon":{"items":[{"id":9,"name":"Unreleased","original_price":null,"final_price":0}]},
		"new_releases":{"items":[{"id":10,"name":"New","original_price":2000,"final_price":2000}]}}`)
	})
	s := newPublicStoreService(f.http, cacheEnv{now: time.Now})
	for range 2 {
		h := checkCached(t, "store highlights", s.fetchHighlights(t.Context(), "US", "english", false))
		if len(h.Specials) != 6 || len(h.TopSellers) != 2 || len(h.ComingSoon) != 1 || len(h.NewReleases) != 1 || len(h.FreeHighlights) != 2 {
			t.Fatalf("wrong featured buckets: %+v", h)
		}
		if h.ComingSoon[0].IsFree || h.ComingSoon[0].Price != nil ||
			h.FreeHighlights[0].AppID != 7 || h.FreeHighlights[0].IsFree || !h.FreeHighlights[1].IsFree {
			t.Fatalf("unreleased, free-to-play, and discounted games should stay distinct: %+v", h)
		}
	}
	if f.hit(featuredCategoriesPath) != 1 {
		t.Fatal("featured data should come from one cached response")
	}
}

func TestRegionalPricesNormalizeCapAndPersist(t *testing.T) {
	f := newFakeSteam(t, 2*time.Second)
	id := appIDText(firstApp)
	seen := make(chan string, 5)
	release := make(chan struct{})
	t.Cleanup(syncClose(release))
	f.handle(appDetailsPath, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		country := q.Get("cc")
		if q.Get("appids") != id || q.Get("filters") != "price_overview" || q.Get("l") != "english" {
			t.Error("regional quote request should use the price filter")
		}
		seen <- country
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		fmt.Fprintf(w, `{%q:{"success":true,"data":{"price_overview":{"currency":%q,"final":600,"initial":1000,"discount_percent":40,"final_formatted":"6.00","initial_formatted":"10.00"}}}}`, id, storeCurrency(country))
	})
	now, _ := syntheticClock()
	dir := t.TempDir()
	makeService := func() *publicStoreService {
		return newPublicStoreService(f.http, cacheEnv{disk: newCacheDisk(dir, config{}.cacheLimit()), now: now})
	}
	regions := []string{" cn ", "hk", "CN", "  ", "JP", "not-a-country", "us", "GB", "DE"}
	expected := []string{"CN", "HK", "JP", "US", "GB"}
	s := makeService()
	done := make(chan []regionalPriceReading, 1)
	go func() { done <- s.fetchRegionalPrices(t.Context(), firstApp, "en", regions, false) }()
	for range steamConcurrency {
		receiveCache(t, seen)
	}
	if len(seen) != 0 {
		t.Fatal("regional lookup exceeded concurrency limit")
	}
	close(release)
	for _, prices := range [][]regionalPriceReading{
		receiveCache(t, done),
		makeService().fetchRegionalPrices(t.Context(), firstApp, "english", regions, false),
		makeService().fetchRegionalPrices(t.Context(), firstApp, "english", nil, false),
	} {
		if len(prices) != len(expected) && len(prices) != 4 {
			t.Fatalf("got %d regional results", len(prices))
		}
		for i, quote := range prices {
			price := checkCached(t, "regional quote", quote.reading)
			if quote.Country != expected[i] || price.Price == nil || price.Price.Currency != storeCurrency(quote.Country) ||
				price.Price.FinalFormatted != "6.00" || price.OriginalFormatted != "10.00" || price.Price.DiscountPercent != 40 || price.IsFree {
				t.Fatalf("wrong regional price for %s: %+v", quote.Country, price)
			}
		}
	}
	if f.hit(appDetailsPath) != 5 {
		t.Fatalf("expected 5 region-specific quotes, got %d calls", f.hit(appDetailsPath))
	}
}

func TestRegionalPricesDistinguishFreeFromMissingAndRefresh(t *testing.T) {
	f := newFakeSteam(t, 2*time.Second)
	id := appIDText(firstApp)
	f.handle(appDetailsPath, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		country := q.Get("cc")
		switch q.Get("filters") {
		case "price_overview":
			switch country {
			case "HK":
				fmt.Fprintf(w, `{%q:{"success":true,"data":{"price_overview":{"currency":"HKD","initial":2000,"final":0,"discount_percent":100}}}}`, id)
			case "US":
				http.Error(w, "rate limited", http.StatusTooManyRequests)
			default:
				fmt.Fprintf(w, `{%q:{"success":true,"data":[]}}`, id)
			}
		case "basic":
			fmt.Fprintf(w, `{%q:{"success":true,"data":{"is_free":%t}}}`, id, country == "CN")
		default:
			t.Error("unexpected price query")
		}
	})
	now, advance := syntheticClock()
	var work cacheWork
	work.init(context.Background(), nil)
	t.Cleanup(work.Close)
	s := newPublicStoreService(f.http, cacheEnv{disk: newCacheDisk(t.TempDir(), config{}.cacheLimit()), work: &work, now: now})
	prices := s.fetchRegionalPrices(t.Context(), firstApp, "english", nil, false)
	if len(prices) != 4 {
		t.Fatalf("expected the four default regions, got %+v", prices)
	}
	cn := checkCached(t, "free CN quote", prices[0].reading)
	hk := checkCached(t, "discounted HK quote", prices[1].reading)
	jp := checkCached(t, "unavailable JP quote", prices[2].reading)
	if !cn.IsFree || cn.Price.Currency != "CNY" || hk.IsFree || hk.Price.Final != 0 || hk.Price.DiscountPercent != 100 ||
		jp.IsFree || jp.Price != nil || prices[3].Issue != problemRateLimited || f.hit(appDetailsPath) != 6 {
		t.Fatalf("free vs. temporary discounts vs. unavailable quotes: %+v / %+v / %+v", cn, hk, jp)
	}

	advance(6 * time.Hour)
	f.reply(appDetailsPath, http.StatusOK, fmt.Sprintf(`{%q:{"success":true,"data":{"price_overview":{"currency":"CNY","initial":1000,"final":1000}}}}`, id))
	current := s.fetchRegionalPrices(t.Context(), firstApp, "english", []string{"CN"}, false)[0]
	if !current.Stale || current.Data != cn {
		t.Fatalf("expired region should show its stale quote during refresh: %+v", current)
	}
	waitForCache(t, func() bool {
		quote := s.fetchRegionalPrices(t.Context(), firstApp, "english", []string{"CN"}, false)[0]
		return !quote.Stale && quote.Data != nil && quote.Data.Price.Final == 1000
	})
}
