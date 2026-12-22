package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
)

const (
	appReviewsPath    = "/appreviews/"
	richReviewsTTL    = 6 * time.Hour
	regionalPricesTTL = 6 * time.Hour
	regionalPriceMax  = 5
)

type richStoreDetail struct {
	publicStoreGameDetail
	AboutTheGame       string
	Developers         []string
	Publishers         []string
	Genres             []string
	Categories         []discoveryCategory
	Features           *discoveryFeatures
	SteamDeck          string
	SupportedLanguages string
	PCRequirements     storePCRequirements
	DLCs               []uint32
	DLCCount           int
}

type storePCRequirements struct {
	Minimum     string `json:"minimum"`
	Recommended string `json:"recommended"`
}

type storeReviewSummary struct {
	ScoreDesc       string
	TotalPositive   uint32
	TotalNegative   uint32
	TotalReviews    uint32
	PositivePercent float64
}

// Reviews and details age independently. A failure in either read leaves the
// other result available, with its own cache timestamp and status.
type richStorePage struct {
	Detail  reading[richStoreDetail]
	Reviews reading[storeReviewSummary]
}

func (s *publicStoreService) fetchRichStorePage(ctx context.Context, appID uint32, country, language string, refresh bool) (out richStorePage) {
	country = strings.ToUpper(strings.TrimSpace(country))
	if country == "" {
		country = defaultCountry
	}
	if !validCountryCode(country) {
		out.Detail.Issue = problemCountry
		return out
	}
	if appID == 0 {
		out.Detail.Issue = problemBadCall
		return out
	}
	language = storePageLanguage(language)
	epoch := s.disk.Generation()
	app := appIDText(appID)
	var reads sync.WaitGroup
	reads.Go(func() {
		supplement, cancel := context.WithTimeout(ctx, detailSupplementBudget)
		defer cancel()
		out.Reviews = s.reviews.Read(supplement, language+"/"+app, richReviewsTTL, refresh, func(ctx context.Context) (*storeReviewSummary, problem) {
			return s.loadStoreReviews(ctx, appID, language)
		})
	})
	out.Detail = s.richDetails.Read(ctx, country+"/"+language+"/"+app, publicStoreDetailTTL, refresh, func(ctx context.Context) (*richStoreDetail, problem) {
		return s.loadRichStoreDetail(ctx, appID, country, language)
	})
	if s.images != nil && out.Detail.Data != nil {
		s.images.recordArtworkAt(map[uint32]appArtwork{appID: out.Detail.Data.Artwork}, epoch)
	}
	reads.Wait()
	return out
}

func storePageLanguage(language string) string {
	if normalized, valid := discoveryLanguage(language, "english"); valid {
		return normalized
	}
	return "english"
}

func (s *publicStoreService) readAppDetails(ctx context.Context, appID uint32, country, language, filters string) (json.RawMessage, problem) {
	id := appIDText(appID)
	params := url.Values{"appids": {id}, "cc": {country}, "l": {language}}
	if filters != "" {
		params.Set("filters", filters)
	}
	var reply map[string]struct {
		Success *bool           `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if issue := s.get(ctx, storeBase+appDetailsPath, params, &reply); issue != "" {
		return nil, issue
	}
	entry := reply[id]
	if entry.Success == nil {
		return nil, problemResponse
	}
	if !*entry.Success {
		return nil, problemMissing
	}
	return entry.Data, ""
}

type storeBasicDetailsWire struct {
	AppID            uint32            `json:"steam_appid"`
	Name             string            `json:"name"`
	ShortDescription string            `json:"short_description"`
	HeaderImage      string            `json:"header_image"`
	Controller       string            `json:"controller_support"`
	IsFree           bool              `json:"is_free"`
	ReleaseDate      *discoveryRelease `json:"release_date"`
	Platforms        struct {
		Windows bool `json:"windows"`
		Mac     bool `json:"mac"`
		Linux   bool `json:"linux"`
	} `json:"platforms"`
	PriceOverview *storePriceOverview `json:"price_overview"`
}

func (s *publicStoreService) basicStoreDetail(appID uint32, country string, data storeBasicDetailsWire) publicStoreGameDetail {
	detail := publicStoreGameDetail{
		AppID:            appID,
		Name:             s.client.text(data.Name),
		ShortDescription: strings.Join(strings.Fields(cleanStoreHTML(data.ShortDescription, 500)), " "),
		IsFree:           data.IsFree,
		Platforms:        storePlatforms(data.Platforms.Windows, data.Platforms.Mac, data.Platforms.Linux),
		Artwork:          appArtwork{HeaderPath: extractStoreAssetPath(data.HeaderImage)},
	}
	if data.ReleaseDate != nil {
		detail.ComingSoon = data.ReleaseDate.ComingSoon
		detail.ReleaseDate = cleanText(data.ReleaseDate.Date, 40)
	}
	detail.Price, detail.OriginalUnits = s.storePrice(data.PriceOverview, country)
	if detail.Price != nil && detail.OriginalUnits <= detail.Price.Final {
		detail.OriginalUnits = 0
	}
	return detail
}

func (s *publicStoreService) loadRichStoreDetail(ctx context.Context, appID uint32, country, language string) (*richStoreDetail, problem) {
	ctx, cancel := context.WithTimeout(ctx, publicStoreTimeout)
	defer cancel()
	// appdetails does not expose Steam Deck. The same StoreBrowse platform
	// lookup used by Discovery can run while appdetails is in flight.
	deck := make(chan string, 1)
	go func() {
		items, _ := s.client.browseStoreBatch(ctx, []uint32{appID}, country, language, storeDataRequest{Platforms: true})
		item := items[appID]
		category := 0
		if item.Success == 1 && !item.Restricted {
			category = item.Platforms.Deck
		}
		deck <- deckStatus(category)
	}()
	raw, issue := s.readAppDetails(ctx, appID, country, language, "")
	if issue != "" {
		return nil, issue
	}
	var data struct {
		storeBasicDetailsWire
		AboutTheGame string              `json:"about_the_game"`
		Developers   []string            `json:"developers"`
		Publishers   []string            `json:"publishers"`
		Categories   []discoveryCategory `json:"categories"`
		Genres       []struct {
			Name string `json:"description"`
		} `json:"genres"`
		SupportedLanguages string          `json:"supported_languages"`
		PCRequirements     json.RawMessage `json:"pc_requirements"`
		DLCs               []uint32        `json:"dlc"`
		Screenshots        []struct {
			Thumbnail string `json:"path_thumbnail"`
			Full      string `json:"path_full"`
		} `json:"screenshots"`
	}
	if json.Unmarshal(raw, &data) != nil || data.AppID != appID || strings.TrimSpace(data.Name) == "" {
		return nil, problemResponse
	}

	detail := &richStoreDetail{
		publicStoreGameDetail: s.basicStoreDetail(appID, country, data.storeBasicDetailsWire),
		AboutTheGame:          storeAboutMarkdown(data.AboutTheGame),
		Developers:            s.storeNames(data.Developers),
		Publishers:            s.storeNames(data.Publishers),
		Features:              storeFeatures(data.Categories, data.Controller),
		SupportedLanguages:    cleanStoreHTML(data.SupportedLanguages, 2_000),
	}
	// Steam sends an empty array for titles without PC requirements.
	var pc storePCRequirements
	if json.Unmarshal(data.PCRequirements, &pc) == nil {
		detail.PCRequirements = storePCRequirements{
			Minimum: cleanStoreHTML(pc.Minimum, 3_000), Recommended: cleanStoreHTML(pc.Recommended, 3_000),
		}
	}
	for _, genre := range data.Genres[:min(len(data.Genres), 16)] {
		if name := cleanText(genre.Name, tagNameRunes); name != "" {
			detail.Genres = append(detail.Genres, name)
		}
	}
	for _, category := range data.Categories[:min(len(data.Categories), 48)] {
		if category.Name = cleanText(category.Name, tagNameRunes); category.ID != 0 && category.Name != "" {
			detail.Categories = append(detail.Categories, category)
		}
	}
	seen := make(map[uint32]bool, len(data.DLCs))
	for _, id := range data.DLCs {
		if id != 0 && !seen[id] {
			detail.DLCs = append(detail.DLCs, id)
			seen[id] = true
		}
	}
	detail.DLCCount = len(detail.DLCs)
	index := 0
	for _, screenshot := range data.Screenshots {
		// Steam's thumbnails fit the existing image proxy's byte limit.
		path := extractStoreScreenshotPath(appID, screenshot.Thumbnail)
		if path == "" {
			path = extractStoreScreenshotPath(appID, screenshot.Full)
		}
		if path != "" && !slices.Contains(detail.Artwork.ScreenshotPaths[:index], path) {
			detail.Artwork.ScreenshotPaths[index] = path
			index++
			if index == len(detail.Artwork.ScreenshotPaths) {
				break
			}
		}
	}
	detail.SteamDeck = <-deck
	return detail, ""
}

func (s *publicStoreService) storeNames(raw []string) []string {
	var out []string
	for _, name := range raw[:min(len(raw), 32)] {
		if name = s.client.text(name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

func cleanStoreHTML(raw string, limit int) string {
	tokens := html.NewTokenizer(strings.NewReader(raw))
	var text strings.Builder
	var hidden atom.Atom
	for kind := tokens.Next(); kind != html.ErrorToken; kind = tokens.Next() {
		switch kind {
		case html.TextToken:
			if hidden == 0 {
				text.WriteString(strings.Map(func(r rune) rune {
					if unicode.IsControl(r) {
						return ' '
					}
					return r
				}, string(tokens.Text())))
			}
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			name, _ := tokens.TagName()
			tag := atom.Lookup(name)
			if hidden != 0 {
				if kind == html.EndTagToken && tag == hidden {
					hidden = 0
				}
				continue
			}
			switch tag {
			case atom.Script, atom.Style, atom.Iframe:
				if kind == html.StartTagToken {
					hidden = tag
				}
			case atom.P, atom.Div, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
				text.WriteString("\n\n")
			case atom.Br, atom.Li, atom.Tr:
				text.WriteByte('\n')
			}
		}
	}
	var out strings.Builder
	emptyLine := false
	for line := range strings.SplitSeq(text.String(), "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" {
			emptyLine = true
			continue
		}
		if out.Len() != 0 {
			out.WriteByte('\n')
			if emptyLine {
				out.WriteByte('\n')
			}
		}
		out.WriteString(line)
		emptyLine = false
	}
	return truncateRunes(out.String(), limit)
}

var storeMarkdownEscaper = strings.NewReplacer(
	"&", "&amp;", "<", "&lt;", ">", "&gt;", "\\", "\\\\",
	"`", "\\`", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]", "#", "\\#", "~", "\\~",
)

func storeAboutMarkdown(raw string) string {
	const limit = 8_000
	return truncateRunes(storeMarkdownEscaper.Replace(cleanStoreHTML(raw, limit)), limit)
}

func (s *publicStoreService) loadStoreReviews(ctx context.Context, appID uint32, language string) (*storeReviewSummary, problem) {
	ctx, cancel := context.WithTimeout(ctx, publicStoreTimeout)
	defer cancel()
	var reply struct {
		Success int                `json:"success"`
		Summary steamReviewSummary `json:"query_summary"`
	}
	params := url.Values{
		"json": {"1"}, "filter": {"all"}, "language": {"all"}, "purchase_type": {"all"},
		"num_per_page": {"1"}, "l": {language},
	}
	switch issue := s.get(ctx, storeBase+appReviewsPath+appIDText(appID), params, &reply); issue {
	case "":
		if reply.Success != 1 {
			return nil, problemResponse
		}
	case problemResponse:
		// Some Store frontends redirect appreviews to the Store home. The
		// public Steam reviews service supplies the same summary.
		summary, matching, apiIssue := s.client.reviewSummary(ctx, appID, language, 0)
		if apiIssue != "" {
			return nil, apiIssue
		}
		if summary.Total == nil && matching != nil && *matching == 0 {
			return &storeReviewSummary{}, ""
		}
		reply.Summary = summary
	default:
		return nil, issue
	}
	summary := reply.Summary
	stats := summary.stats()
	if stats == nil {
		return nil, problemResponse
	}
	out := &storeReviewSummary{ScoreDesc: stats.Summary, TotalReviews: stats.Count}
	if stats.Count > 0 {
		out.TotalPositive = *summary.Positive
		out.PositivePercent = *stats.PositivePercent
	}
	out.TotalNegative = out.TotalReviews - out.TotalPositive
	if summary.Negative != nil && *summary.Negative != out.TotalNegative {
		return nil, problemResponse
	}
	return out, ""
}

type storePriceOverview struct {
	Currency         string  `json:"currency"`
	Initial          uint32  `json:"initial"`
	Final            *uint32 `json:"final"`
	Discount         int     `json:"discount_percent"`
	InitialFormatted string  `json:"initial_formatted"`
	FinalFormatted   string  `json:"final_formatted"`
}

func (s *publicStoreService) storePrice(p *storePriceOverview, country string) (*storePrice, uint32) {
	if p == nil || p.Final == nil {
		return nil, 0
	}
	price := &storePrice{
		Currency:        normalizeCurrency(p.Currency, country),
		Final:           *p.Final,
		DiscountPercent: market.ClampDiscount(p.Discount),
		FinalFormatted:  s.client.text(p.FinalFormatted),
	}
	if price.DiscountPercent == 0 {
		price.DiscountPercent = market.DiscountPercent(p.Initial, price.Final)
	}
	if price.FinalFormatted == "" {
		price.FinalFormatted = formatCurrencyAmount(price.Currency, price.Final)
	}
	return price, max(p.Initial, price.Final)
}

type storeRegionalPrice struct {
	Price             *storePrice
	OriginalUnits     uint32
	OriginalFormatted string
	IsFree            bool
}

type regionalPriceReading struct {
	Country string
	reading[storeRegionalPrice]
}

func (s *publicStoreService) fetchRegionalPrices(ctx context.Context, appID uint32, language string, regions []string, refresh bool) []regionalPriceReading {
	if len(regions) == 0 {
		regions = []string{"CN", "HK", "JP", "US"}
	}
	countries := make([]string, 0, regionalPriceMax)
	for _, input := range regions {
		country := strings.ToUpper(strings.TrimSpace(input))
		if validCountryCode(country) && !slices.Contains(countries, country) {
			countries = append(countries, country)
			if len(countries) == regionalPriceMax {
				break
			}
		}
	}
	language = storePageLanguage(language)
	results := runBatches(ctx, countries, 1, publicStoreTimeout, func(ctx context.Context, region []string) (reading[storeRegionalPrice], problem) {
		return s.fetchRegionalPrice(ctx, appID, region[0], language, refresh), ""
	})
	out := make([]regionalPriceReading, len(results))
	for i, result := range results {
		quote := result.Value
		if result.Issue != "" {
			quote.Issue = result.Issue
		}
		out[i] = regionalPriceReading{countries[i], quote}
	}
	return out
}

func (s *publicStoreService) fetchRegionalPrice(ctx context.Context, appID uint32, country, language string, refresh bool) reading[storeRegionalPrice] {
	if appID == 0 {
		return reading[storeRegionalPrice]{Issue: problemBadCall}
	}
	key := country + "/" + language + "/" + appIDText(appID)
	return s.regionalPrices.Read(ctx, key, regionalPricesTTL, refresh, func(ctx context.Context) (*storeRegionalPrice, problem) {
		ctx, cancel := context.WithTimeout(ctx, publicStoreTimeout)
		defer cancel()
		return s.loadRegionalPrice(ctx, appID, country, language)
	})
}

func (s *publicStoreService) loadRegionalPrice(ctx context.Context, appID uint32, country, language string) (*storeRegionalPrice, problem) {
	raw, issue := s.readAppDetails(ctx, appID, country, language, "price_overview")
	if issue != "" {
		return nil, issue
	}
	var data struct {
		PriceOverview *storePriceOverview `json:"price_overview"`
		IsFree        *bool               `json:"is_free"`
	}
	if !bytes.Equal(bytes.TrimSpace(raw), []byte("[]")) && json.Unmarshal(raw, &data) != nil {
		return nil, problemResponse
	}
	if p := data.PriceOverview; p != nil {
		price, original := s.storePrice(p, country)
		if price == nil {
			return nil, problemResponse
		}
		formatted := s.client.text(p.InitialFormatted)
		if formatted == "" && original == price.Final {
			formatted = price.FinalFormatted
		} else if formatted == "" {
			formatted = formatCurrencyAmount(price.Currency, original)
		}
		isFree := price.Final == 0 && original == 0 && price.DiscountPercent == 0
		return &storeRegionalPrice{Price: price, OriginalUnits: original, OriginalFormatted: formatted, IsFree: isFree}, ""
	}
	// A successful price-only response can be empty for both free and
	// unpriced titles. Read the explicit Store flag before labeling it free.
	if data.IsFree == nil {
		raw, issue = s.readAppDetails(ctx, appID, country, language, "basic")
		if issue != "" {
			return nil, issue
		}
		if json.Unmarshal(raw, &data) != nil || data.IsFree == nil {
			return nil, problemResponse
		}
	}
	if !*data.IsFree {
		return &storeRegionalPrice{}, ""
	}
	currency := storeCurrency(country)
	formatted := formatCurrencyAmount(currency, 0)
	return &storeRegionalPrice{
		Price: &storePrice{Currency: currency, FinalFormatted: formatted}, OriginalFormatted: formatted, IsFree: true,
	}, ""
}
