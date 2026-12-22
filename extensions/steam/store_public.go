package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const (
	storeSearchAPIPath     = "/api/storesearch"
	featuredCategoriesPath = "/api/featuredcategories"

	publicStoreTimeout    = 4 * time.Second
	publicStoreMaxBytes   = 512 << 10
	featuredHighlightsTTL = time.Hour
	storeSearchCacheTTL   = 30 * time.Minute
	publicStoreDetailTTL  = 24 * time.Hour

	featuredCategoryLimit = 6
	storeSearchLimit      = 12
	knownStoreItemCap     = 256
)

type publicStoreItem struct {
	AppID         uint32
	Name          string
	Price         *storePrice
	OriginalUnits uint32
	IsFree        bool
	Artwork       appArtwork
}

type publicStoreHighlights struct {
	Specials       []publicStoreItem
	TopSellers     []publicStoreItem
	ComingSoon     []publicStoreItem
	NewReleases    []publicStoreItem
	FreeHighlights []publicStoreItem
	Artwork        map[uint32]appArtwork
}

type publicStoreSearchResult struct {
	Query   string
	Total   int
	Items   []publicStoreItem
	Artwork map[uint32]appArtwork
}

type publicStoreGameDetail struct {
	CategoryIDs      []uint32 `json:"category_ids,omitempty"`
	AppID            uint32
	Name             string
	ShortDescription string
	IsFree           bool
	ComingSoon       bool
	ReleaseDate      string
	Platforms        []string
	Price            *storePrice
	OriginalUnits    uint32
	Artwork          appArtwork
}

// publicStoreService handles zero-account, zero-key public Steam Store reads.
type publicStoreService struct {
	client steamClient
	cacheEnv
	highlights     keyedCache[publicStoreHighlights]
	searches       keyedCache[publicStoreSearchResult]
	details        keyedCache[publicStoreGameDetail]
	richDetails    keyedCache[richStoreDetail]
	reviews        keyedCache[storeReviewSummary]
	regionalPrices keyedCache[storeRegionalPrice]
	images         *imageProxy

	mu         sync.Mutex
	known      map[uint32]publicStoreItem
	knownOrder []uint32
	knownEpoch uint64
}

func newPublicStoreService(client *http.Client, env cacheEnv) *publicStoreService {
	return &publicStoreService{
		client:         steamClient{http: client},
		cacheEnv:       env,
		highlights:     newKeyedCache[publicStoreHighlights](env, "store_highlights"),
		searches:       newKeyedCache[publicStoreSearchResult](env, "store_search"),
		details:        newKeyedCache[publicStoreGameDetail](env, "store_details"),
		richDetails:    newKeyedCache[richStoreDetail](env, "store_rich_details"),
		reviews:        newKeyedCache[storeReviewSummary](env, "store_rich_reviews"),
		regionalPrices: newKeyedCache[storeRegionalPrice](env, "store_regional_prices"),
		known:          make(map[uint32]publicStoreItem),
	}
}

func (s *publicStoreService) syncKnownLocked() {
	if epoch := s.disk.Generation(); epoch != s.knownEpoch {
		clear(s.known)
		s.knownOrder = nil
		s.knownEpoch = epoch
	}
}

func (s *publicStoreService) get(ctx context.Context, target string, params url.Values, out any) problem {
	ctx, cancel := context.WithTimeout(ctx, publicStoreTimeout)
	defer cancel()
	return s.client.readBoundedJSON(ctx, target, params, false, publicStoreMaxBytes, out)
}

func (s *publicStoreService) rememberItems(items []publicStoreItem, epoch uint64) {
	if s == nil || len(items) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncKnownLocked()
	if epoch != s.knownEpoch {
		return
	}
	for _, item := range items {
		if item.AppID == 0 {
			continue
		}
		if _, exists := s.known[item.AppID]; !exists {
			if len(s.knownOrder) >= knownStoreItemCap {
				evict := s.knownOrder[0]
				s.knownOrder = s.knownOrder[1:]
				delete(s.known, evict)
			}
			s.knownOrder = append(s.knownOrder, item.AppID)
		}
		s.known[item.AppID] = item
	}
}

func (s *publicStoreService) lookupKnown(appID uint32) (publicStoreItem, bool) {
	if s == nil || appID == 0 {
		return publicStoreItem{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncKnownLocked()
	item, ok := s.known[appID]
	return item, ok
}

func (s *publicStoreService) fetchHighlights(ctx context.Context, country, language string, refresh bool) reading[publicStoreHighlights] {
	scope := country + "/" + language
	epoch := s.disk.Generation()
	r := s.highlights.Read(ctx, scope, featuredHighlightsTTL, refresh, func(ctx context.Context) (*publicStoreHighlights, problem) {
		return s.loadFeaturedCategories(ctx, country, language)
	})
	if r.Data != nil {
		s.rememberItems(r.Data.ComingSoon, epoch)
		s.rememberItems(r.Data.NewReleases, epoch)
		s.rememberItems(r.Data.Specials, epoch)
		s.rememberItems(r.Data.TopSellers, epoch)
		s.rememberItems(r.Data.FreeHighlights, epoch)
	}
	return r
}

func (s *publicStoreService) loadFeaturedCategories(ctx context.Context, country, language string) (*publicStoreHighlights, problem) {
	type featuredItemWire struct {
		ID                uint32  `json:"id"`
		Type              int     `json:"type"`
		Name              string  `json:"name"`
		Discounted        bool    `json:"discounted"`
		DiscountPercent   int     `json:"discount_percent"`
		OriginalPrice     *uint32 `json:"original_price"`
		FinalPrice        *uint32 `json:"final_price"`
		Currency          string  `json:"currency"`
		LargeCapsuleImage string  `json:"large_capsule_image"`
		SmallCapsuleImage string  `json:"small_capsule_image"`
		HeaderImage       string  `json:"header_image"`
	}
	type featuredBucketWire struct {
		Items []featuredItemWire `json:"items"`
	}
	var reply struct {
		Specials    *featuredBucketWire `json:"specials"`
		TopSellers  *featuredBucketWire `json:"top_sellers"`
		ComingSoon  *featuredBucketWire `json:"coming_soon"`
		NewReleases *featuredBucketWire `json:"new_releases"`
	}
	params := url.Values{"cc": {country}, "l": {language}}
	if issue := s.get(ctx, storeBase+featuredCategoriesPath, params, &reply); issue != "" {
		return nil, issue
	}
	out := &publicStoreHighlights{Artwork: make(map[uint32]appArtwork)}
	freeSeen := make(map[uint32]bool, featuredCategoryLimit)
	parseBucket := func(bucket *featuredBucketWire, comingSoon, collectFree bool) []publicStoreItem {
		if bucket == nil || len(bucket.Items) == 0 {
			return nil
		}
		items := make([]publicStoreItem, 0, min(len(bucket.Items), featuredCategoryLimit))
		seen := make(map[uint32]bool, featuredCategoryLimit)
		for _, raw := range bucket.Items {
			// Steam type 0 denotes an App (1 = package, 2 = bundle).
			if raw.Type != 0 || raw.ID == 0 || seen[raw.ID] {
				continue
			}
			seen[raw.ID] = true
			item := publicStoreItem{
				AppID: raw.ID,
				Name:  s.client.text(raw.Name),
			}
			currency := normalizeCurrency(raw.Currency, country)
			if raw.FinalPrice != nil {
				discount := market.ClampDiscount(raw.DiscountPercent)
				var orig uint32
				if raw.OriginalPrice != nil {
					orig = *raw.OriginalPrice
				}
				if discount == 0 && orig > *raw.FinalPrice && orig > 0 {
					discount = market.DiscountPercent(orig, *raw.FinalPrice)
				}
				if *raw.FinalPrice == 0 && orig == 0 && !raw.Discounted {
					// Coming Soon entries use a zero placeholder when no
					// purchase option has been published.
					item.IsFree = !comingSoon
				} else {
					item.Price = &storePrice{
						Currency:        currency,
						Final:           *raw.FinalPrice,
						FinalFormatted:  formatCurrencyAmount(currency, *raw.FinalPrice),
						DiscountPercent: discount,
					}
					if orig > *raw.FinalPrice {
						item.OriginalUnits = orig
					}
				}
			}
			free := collectFree && len(out.FreeHighlights) < featuredCategoryLimit && !freeSeen[item.AppID] &&
				(item.IsFree || item.Price != nil && item.Price.Final == 0 && item.Price.DiscountPercent == 100)
			if len(items) == featuredCategoryLimit && !free {
				continue
			}
			art := appArtwork{
				HeaderPath:  extractStoreAssetPath(raw.HeaderImage),
				CapsulePath: firstNonEmpty(extractStoreAssetPath(raw.SmallCapsuleImage), extractStoreAssetPath(raw.LargeCapsuleImage)),
			}
			if art.HeaderPath != "" || art.CapsulePath != "" {
				item.Artwork = art
				out.Artwork[raw.ID] = mergeArtwork(out.Artwork[raw.ID], art)
			}
			if len(items) < featuredCategoryLimit {
				items = append(items, item)
			}
			if free {
				out.FreeHighlights = append(out.FreeHighlights, item)
				freeSeen[item.AppID] = true
			}
			if len(items) == featuredCategoryLimit && (!collectFree || len(out.FreeHighlights) == featuredCategoryLimit) {
				break
			}
		}
		return items
	}
	out.Specials = parseBucket(reply.Specials, false, true)
	out.TopSellers = parseBucket(reply.TopSellers, false, true)
	out.ComingSoon = parseBucket(reply.ComingSoon, true, false)
	out.NewReleases = parseBucket(reply.NewReleases, false, false)
	return out, ""
}

func (s *publicStoreService) fetchSearch(ctx context.Context, query, country, language string, refresh bool) reading[publicStoreSearchResult] {
	trimmed := strings.TrimSpace(query)
	scope := country + "/" + language + "/" + strings.ToLower(trimmed)
	epoch := s.disk.Generation()
	r := s.searches.Read(ctx, scope, storeSearchCacheTTL, refresh, func(ctx context.Context) (*publicStoreSearchResult, problem) {
		return s.loadStoreSearch(ctx, trimmed, country, language)
	})
	if r.Data != nil {
		s.rememberItems(r.Data.Items, epoch)
	}
	return r
}

func (s *publicStoreService) fetchFilteredSearch(ctx context.Context, query, platform, tagID, country, language string, refresh bool) reading[publicStoreSearchResult] {
	trimmed := strings.TrimSpace(query)
	lang := storePageLanguage(language)
	scope := country + "/filter/" + lang + "/" + platform + "/" + tagID + "/" + strings.ToLower(trimmed)
	epoch := s.disk.Generation()
	r := s.searches.Read(ctx, scope, storeSearchCacheTTL, refresh, func(ctx context.Context) (*publicStoreSearchResult, problem) {
		return s.loadFilteredStoreSearch(ctx, trimmed, platform, tagID, country, lang)
	})
	if r.Data != nil {
		s.rememberItems(r.Data.Items, epoch)
	}
	return r
}

func (s *publicStoreService) loadFilteredStoreSearch(ctx context.Context, query, platform, tagID, country, language string) (*publicStoreSearchResult, problem) {
	params := url.Values{
		"query":     {""},
		"infinite":  {"1"},
		"start":     {"0"},
		"count":     {strconv.Itoa(storeSearchLimit)},
		"category1": {"998"},
		"cc":        {country},
		"l":         {language},
	}
	if query != "" {
		params.Set("term", query)
	}
	switch platform {
	case storePlatformWindows:
		params.Set("os", "win")
	case storePlatformMacOS:
		params.Set("os", "mac")
	case storePlatformLinux:
		params.Set("os", "linux")
	case storePlatformDeck:
		params.Set("deck_compatibility", "2,3")
	}
	if tagID != "" && tagID != storeTagAll {
		params.Set("tags", tagID)
	}
	var reply struct {
		Success int     `json:"success"`
		Total   *int    `json:"total_count"`
		HTML    *string `json:"results_html"`
	}
	if issue := s.get(ctx, storeBase+storeSearchPath, params, &reply); issue != "" {
		return nil, issue
	}
	if reply.Success != 1 || reply.Total == nil || *reply.Total < 0 || reply.HTML == nil {
		return nil, problemResponse
	}
	doc, err := html.Parse(strings.NewReader(*reply.HTML))
	if err != nil {
		return nil, problemResponse
	}
	currency := storeCurrency(country)
	items := make([]publicStoreItem, 0, storeSearchLimit)
	seen := make(map[uint32]bool, storeSearchLimit)
	deckFilter := platform == storePlatformDeck
	for node := range doc.Descendants() {
		if node.DataAtom != atom.A || !hasStoreClass(node, "search_result_row") {
			continue
		}
		id, err := strconv.ParseUint(storeAttr(node, "data-ds-appid"), 10, 32)
		if err != nil || id == 0 || storeAttr(node, "data-ds-itemkey") != "App_"+appIDText(uint32(id)) {
			continue
		}
		appID := uint32(id)
		if seen[appID] {
			continue
		}
		cand := parseSearchRow(node, appID, deckFilter)
		if cand.Name == "" {
			continue
		}
		if platform != storePlatformAll && !cand.supports([]string{platform}) {
			continue
		}
		seen[appID] = true
		item := publicStoreItem{AppID: appID, Name: cand.Name}
		if cand.Price != nil {
			if cand.Price.Final == 0 && cand.Price.DiscountPercent == 0 {
				item.IsFree = true
			} else {
				formatted := cand.Price.FinalFormatted
				if formatted == "" {
					formatted = formatCurrencyAmount(currency, cand.Price.Final)
				}
				item.Price = &storePrice{
					Currency:        currency,
					Final:           cand.Price.Final,
					FinalFormatted:  formatted,
					DiscountPercent: market.ClampDiscount(cand.Price.DiscountPercent),
				}
			}
		}
		items = append(items, item)
		if len(items) >= storeSearchLimit {
			break
		}
	}
	total := *reply.Total
	if total < len(items) {
		total = len(items)
	}
	return &publicStoreSearchResult{
		Query: query,
		Total: total,
		Items: items,
	}, ""
}

func (s *publicStoreService) loadStoreSearch(ctx context.Context, query, country, language string) (*publicStoreSearchResult, problem) {
	var reply struct {
		Total int `json:"total"`
		Items []struct {
			Type      string          `json:"type"`
			Name      string          `json:"name"`
			ID        uint32          `json:"id"`
			Price     json.RawMessage `json:"price"`
			TinyImage string          `json:"tiny_image"`
		} `json:"items"`
	}
	params := url.Values{"term": {query}, "cc": {country}, "l": {language}}
	if issue := s.get(ctx, storeBase+storeSearchAPIPath, params, &reply); issue != "" {
		return nil, issue
	}
	items := make([]publicStoreItem, 0, min(len(reply.Items), storeSearchLimit))
	artwork := make(map[uint32]appArtwork)
	seen := make(map[uint32]bool, storeSearchLimit)
	for _, raw := range reply.Items {
		if raw.ID == 0 || seen[raw.ID] || (raw.Type != "" && raw.Type != "app") {
			continue
		}
		seen[raw.ID] = true
		item := publicStoreItem{
			AppID: raw.ID,
			Name:  s.client.text(raw.Name),
		}
		if price, orig, isFree := parseStoreSearchPrice(raw.Price, country, s.client); price != nil || isFree {
			item.Price = price
			item.OriginalUnits = orig
			item.IsFree = isFree
		}
		if capsule := extractStoreAssetPath(raw.TinyImage); capsule != "" {
			art := appArtwork{CapsulePath: capsule}
			item.Artwork = art
			artwork[raw.ID] = art
		}
		items = append(items, item)
		if len(items) >= storeSearchLimit {
			break
		}
	}
	total := reply.Total
	if total < len(items) {
		total = len(items)
	}
	return &publicStoreSearchResult{
		Query:   query,
		Total:   total,
		Items:   items,
		Artwork: artwork,
	}, ""
}

func parseStoreSearchPrice(raw json.RawMessage, country string, client steamClient) (*storePrice, uint32, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, 0, false
	}
	var p struct {
		Currency        string  `json:"currency"`
		Initial         *uint32 `json:"initial"`
		Final           *uint32 `json:"final"`
		DiscountPercent *int    `json:"discount_percent"`
		FinalFormatted  string  `json:"final_formatted"`
	}
	if json.Unmarshal(trimmed, &p) != nil || p.Final == nil {
		return nil, 0, false
	}
	currency := normalizeCurrency(p.Currency, country)
	var orig uint32
	if p.Initial != nil {
		orig = *p.Initial
	}
	discount := 0
	if p.DiscountPercent != nil {
		discount = market.ClampDiscount(*p.DiscountPercent)
	} else if orig > *p.Final && orig > 0 {
		discount = market.DiscountPercent(orig, *p.Final)
	}
	if *p.Final == 0 && orig == 0 && discount == 0 {
		return nil, 0, true
	}
	formatted := client.text(p.FinalFormatted)
	if formatted == "" {
		formatted = formatCurrencyAmount(currency, *p.Final)
	}
	var origUnits uint32
	if orig > *p.Final {
		origUnits = orig
	}
	return &storePrice{
		Currency:        currency,
		Final:           *p.Final,
		FinalFormatted:  formatted,
		DiscountPercent: discount,
	}, origUnits, false
}

func (s *publicStoreService) fetchGameDetail(ctx context.Context, appID uint32, country, language string, refresh bool) reading[publicStoreGameDetail] {
	scope := country + "/" + language + "/" + appIDText(appID)
	return s.details.Read(ctx, scope, publicStoreDetailTTL, refresh, func(ctx context.Context) (*publicStoreGameDetail, problem) {
		return s.loadAppDetail(ctx, appID, country, language)
	})
}

func (s *publicStoreService) loadAppDetail(ctx context.Context, appID uint32, country, language string) (*publicStoreGameDetail, problem) {
	raw, issue := s.readAppDetails(ctx, appID, country, language, "basic,price_overview,release_date,platforms,categories")
	if issue != "" {
		return nil, issue
	}
	var data struct {
		storeBasicDetailsWire
		Categories []discoveryCategory `json:"categories"`
	}
	if json.Unmarshal(raw, &data) != nil || data.AppID != 0 && data.AppID != appID {
		return nil, problemResponse
	}
	detail := s.basicStoreDetail(appID, country, data.storeBasicDetailsWire)
	detail.CategoryIDs = storeCategoryIDs(data.Categories)
	return &detail, ""
}

func extractStoreAssetPath(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return ""
	}
	return storeAssetPath(u.Path)
}

func storeAssetPath(path string) string {
	const marker = "store_item_assets/steam/apps/"
	idx := strings.Index(path, marker)
	if idx < 0 {
		return ""
	}
	candidate := path[idx:]
	if !validStoreAssetPath(candidate) {
		return ""
	}
	return candidate
}

func mergeArtwork(existing, next appArtwork) appArtwork {
	if existing.HeaderPath == "" {
		existing.HeaderPath = next.HeaderPath
	}
	if existing.CapsulePath == "" {
		existing.CapsulePath = next.CapsulePath
	}
	return existing
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func normalizeCurrency(code, country string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	if market.ValidCurrency(code) {
		return code
	}
	return storeCurrency(country)
}

func (d *steamData) publicStoreCountry() string {
	if validCountryCode(d.config.CountryCode) {
		return d.config.CountryCode
	}
	return defaultCountry
}
