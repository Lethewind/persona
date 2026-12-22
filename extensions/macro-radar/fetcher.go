package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	defaultWSCNURL        = "https://api-one-wscn.awtmt.com/apiv1/finance/macrodatas"
	defaultFaireconomyURL = "https://nfs.faireconomy.media/ff_calendar_thisweek.json"
	defaultFedRSSURL      = "https://www.federalreserve.gov/feeds/press_monetary.xml"
	maxFetchBytes         = 4 << 20 // 4 MiB safety cap
)

// Fetcher pulls structured macro calendars, official central bank feeds, and benchmark market closes over HTTPS.
type Fetcher struct {
	Client         *http.Client
	WSCNBaseURL    string
	FaireconomyURL string
	FedRSSURL      string
	YahooBaseURL   string
	UserAgent      string
}

func newFetcher() *Fetcher {
	return &Fetcher{
		Client:         &http.Client{Timeout: 15 * time.Second},
		WSCNBaseURL:    defaultWSCNURL,
		FaireconomyURL: defaultFaireconomyURL,
		FedRSSURL:      defaultFedRSSURL,
		YahooBaseURL:   defaultYahooBaseURL,
		UserAgent:      "Mozilla/5.0 (compatible; Persona-MacroRadar/0.1)",
	}
}

// SyncAll fetches from enabled public sources, deduplicates across sources, and returns normalized events, markets, and health stats.
func (f *Fetcher) SyncAll(ctx context.Context, cfg Config, rules []ThemeRule, now time.Time, loc *time.Location) ([]Event, map[string]MarketSeries, map[string]SourceSync) {
	if loc == nil {
		loc = time.Local
	}
	stamp := now.In(loc).Format(time.RFC3339)
	stats := map[string]SourceSync{}
	var all []Event
	seenKey := map[string]bool{}

	addDedup := func(items []Event) int {
		added := 0
		for _, ev := range items {
			key := dedupFingerprint(ev)
			if seenKey[key] {
				continue
			}
			seenKey[key] = true
			all = append(all, ev)
			added++
		}
		return added
	}

	// 1. Primary source: WallstreetCN macro calendar.
	// WallstreetCN rejects a single request > 31 days (code 60502), so we fetch 3 contiguous <=26d windows
	// covering both the full past ~38 days (full current month-to-date + previous month history) and upcoming catalysts
	// through max(today+26d, end of current month).
	localNow := now.In(loc)
	monthStart := time.Date(localNow.Year(), localNow.Month(), 1, 0, 0, 0, 0, loc)
	monthEnd := time.Date(localNow.Year(), localNow.Month()+1, 1, 0, 0, 0, 0, loc)
	histStart := now.AddDate(0, 0, -38)
	if monthStart.AddDate(0, 0, -7).Before(histStart) {
		histStart = monthStart.AddDate(0, 0, -7)
	}
	futureEnd := now.AddDate(0, 0, 26)
	if monthEnd.After(futureEnd) {
		futureEnd = monthEnd
	}
	type timeWin struct{ start, end time.Time }
	var windows []timeWin
	for cur := histStart; cur.Before(futureEnd); {
		nxt := cur.AddDate(0, 0, 26)
		if nxt.After(futureEnd) {
			nxt = futureEnd
		}
		windows = append(windows, timeWin{start: cur, end: nxt})
		cur = nxt
	}
	wscnStat := SourceSync{LastAttempt: stamp}
	var wscnErr error
	wscnOK := false
	for _, win := range windows {
		items, err := f.fetchWSCN(ctx, win.start.Unix(), win.end.Unix(), cfg, rules, loc)
		if err != nil {
			if wscnErr == nil {
				wscnErr = err
			}
			continue
		}
		wscnOK = true
		wscnStat.ItemCount += addDedup(items)
	}
	if wscnOK {
		wscnStat.LastSuccess = stamp
		if wscnErr != nil {
			wscnStat.LastError = wscnErr.Error()
		}
	} else if wscnErr != nil {
		wscnStat.LastError = wscnErr.Error()
	}
	stats[sourceWSCN] = wscnStat

	// 2. Secondary / fallback source: Faireconomy (ForexFactory weekly JSON).
	if cfg.faireconomyEnabled() {
		ffItems, err := f.fetchFaireconomy(ctx, cfg, rules, loc)
		ffStat := SourceSync{LastAttempt: stamp}
		if err != nil {
			ffStat.LastError = err.Error()
		} else {
			ffStat.LastSuccess = stamp
			// Only add Faireconomy items if WSCN failed OR item doesn't duplicate WSCN on same date+region+high impact.
			if wscnStat.LastError != "" {
				ffStat.ItemCount = addDedup(ffItems)
			} else {
				// Keep unique high-impact US/EU/CN events not already matched in WSCN.
				filtered := make([]Event, 0, len(ffItems))
				for _, ev := range ffItems {
					if ev.Importance >= 3 && !isCoveredByWSCN(ev, all) {
						filtered = append(filtered, ev)
					}
				}
				ffStat.ItemCount = addDedup(filtered)
			}
		}
		stats[sourceFaireconomy] = ffStat
	}

	// 3. Official policy feed: Federal Reserve Monetary Policy Press Releases RSS.
	if cfg.fedRSSEnabled() {
		fedItems, err := f.fetchFedRSS(ctx, rules, now, loc)
		fedStat := SourceSync{LastAttempt: stamp}
		if err != nil {
			fedStat.LastError = err.Error()
		} else {
			fedStat.LastSuccess = stamp
			fedStat.ItemCount = addDedup(fedItems)
		}
		stats[sourceFedRSS] = fedStat
	}

	// 4. Real market daily benchmark closes (S&P 500, TLT, US 10Y Yield, Hang Seng, Shanghai Composite).
	markets, mErr := f.fetchMarkets(ctx, now, loc)
	mStat := SourceSync{LastAttempt: stamp}
	if mErr != nil && len(markets) == 0 {
		mStat.LastError = mErr.Error()
	} else {
		mStat.LastSuccess = stamp
		mStat.ItemCount = len(markets)
	}
	stats[sourceYahooMarkets] = mStat

	return all, markets, stats
}

type wscnResponse struct {
	Code int `json:"code"`
	Data struct {
		Items []wscnItem `json:"items"`
	} `json:"data"`
}

type wscnItem struct {
	ID           int64  `json:"id"`
	PublicDate   int64  `json:"public_date"`
	Country      string `json:"country"`
	CountryID    string `json:"country_id"`
	Title        string `json:"title"`
	Event        string `json:"event"`
	Unit         string `json:"unit"`
	Importance   int    `json:"importance"`
	CalendarKey  string `json:"calendar_key"`
	Actual       string `json:"actual"`
	Forecast     string `json:"forecast"`
	Previous     string `json:"previous"`
	CalendarType string `json:"calendar_type"` // FD or FE
	URI          string `json:"uri"`
}

func (f *Fetcher) fetchWSCN(ctx context.Context, startUnix, endUnix int64, cfg Config, rules []ThemeRule, loc *time.Location) ([]Event, error) {
	url := fmt.Sprintf("%s?start=%d&end=%d", strings.TrimRight(f.WSCNBaseURL, "?"), startUnix, endUnix)
	body, err := f.doGet(ctx, url)
	if err != nil {
		return nil, err
	}
	var resp wscnResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("解析华尔街见闻日历失败: %w", err)
	}
	if resp.Code != 20000 {
		return nil, fmt.Errorf("华尔街见闻日历返回错误码 %d", resp.Code)
	}

	out := make([]Event, 0, len(resp.Data.Items)/3)
	for _, it := range resp.Data.Items {
		title := strings.TrimSpace(it.Title)
		if title == "" {
			title = strings.TrimSpace(it.Event)
		}
		if title == "" || it.PublicDate <= 0 {
			continue
		}
		region := normalizeRegionCode(it.CountryID)
		if region == "" {
			region = normalizeRegionCode(it.Country)
		}
		if !cfg.allowRegion(region) {
			continue
		}
		imp := it.Importance
		if imp < 1 {
			imp = 1
		}
		if imp > 4 {
			imp = 4
		}
		themes := tagThemes(title, "", region, nil, rules)
		// Keep if importance >= configured threshold, OR importance >= 2 and matches a watched portfolio theme.
		if imp < cfg.MinImportance && !(imp >= 2 && cfg.matchesWatchTheme(themes)) {
			continue
		}
		ts := time.Unix(it.PublicDate, 0).In(loc)
		key := strings.TrimSpace(it.CalendarKey)
		if key == "" {
			key = fmt.Sprintf("%d", it.ID)
		}
		kind := kindData
		if strings.EqualFold(it.CalendarType, "FE") {
			kind = kindEvent
		}
		// WSCN uses 00:00 or 12:02 placeholder for all-day FE events.
		allDay := kind == kindEvent && ((ts.Hour() == 0 && ts.Minute() == 0) || (ts.Hour() == 12 && ts.Minute() == 2))
		out = append(out, Event{
			ID:          "wscn_" + sanitizeSnakeID(key),
			Title:       title,
			Region:      region,
			Kind:        kind,
			Source:      sourceWSCN,
			ScheduledAt: ts.Format(time.RFC3339),
			Date:        ts.Format("2006-01-02"),
			AllDay:      allDay,
			Importance:  imp,
			Actual:      strings.TrimSpace(it.Actual),
			Forecast:    strings.TrimSpace(it.Forecast),
			Previous:    strings.TrimSpace(it.Previous),
			Unit:        strings.TrimSpace(it.Unit),
			Themes:      themes,
			URL:         sanitizeHTTPS(it.URI),
		})
	}
	return out, nil
}

type faireconomyItem struct {
	Title    string `json:"title"`
	Country  string `json:"country"`
	Date     string `json:"date"`
	Impact   string `json:"impact"`
	Forecast string `json:"forecast"`
	Previous string `json:"previous"`
}

func (f *Fetcher) fetchFaireconomy(ctx context.Context, cfg Config, rules []ThemeRule, loc *time.Location) ([]Event, error) {
	body, err := f.doGet(ctx, f.FaireconomyURL)
	if err != nil {
		return nil, err
	}
	var items []faireconomyItem
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, fmt.Errorf("解析 ForexFactory 日历失败: %w", err)
	}
	out := make([]Event, 0, len(items))
	for _, it := range items {
		title := strings.TrimSpace(it.Title)
		if title == "" {
			continue
		}
		region := normalizeRegionCode(it.Country)
		if !cfg.allowRegion(region) {
			continue
		}
		imp := 1
		switch strings.ToLower(strings.TrimSpace(it.Impact)) {
		case "high":
			imp = 3
		case "medium":
			imp = 2
		case "low":
			imp = 1
		default:
			continue // skip Holiday/Non-Economic
		}
		themes := tagThemes(title, "", region, nil, rules)
		if imp < cfg.MinImportance && !(imp >= 2 && cfg.matchesWatchTheme(themes)) {
			continue
		}
		ts, err := time.Parse(time.RFC3339, strings.TrimSpace(it.Date))
		if err != nil {
			continue
		}
		ts = ts.In(loc)
		h := sha256.Sum256([]byte(region + "|" + ts.Format("2006-01-02T15:04") + "|" + strings.ToLower(title)))
		out = append(out, Event{
			ID:          "ff_" + hex.EncodeToString(h[:6]),
			Title:       fmt.Sprintf("%s (%s)", title, regionLabel(region)),
			Region:      region,
			Kind:        kindData,
			Source:      sourceFaireconomy,
			ScheduledAt: ts.Format(time.RFC3339),
			Date:        ts.Format("2006-01-02"),
			Importance:  imp,
			Forecast:    strings.TrimSpace(it.Forecast),
			Previous:    strings.TrimSpace(it.Previous),
			Themes:      themes,
		})
	}
	return out, nil
}

type rssFeed struct {
	Channel struct {
		Items []rssItem `xml:"item"`
	} `xml:"channel"`
}

type rssItem struct {
	Title       string `xml:"title"`
	Link        string `xml:"link"`
	GUID        string `xml:"guid"`
	Description string `xml:"description"`
	PubDate     string `xml:"pubDate"`
}

func (f *Fetcher) fetchFedRSS(ctx context.Context, rules []ThemeRule, now time.Time, loc *time.Location) ([]Event, error) {
	body, err := f.doGet(ctx, f.FedRSSURL)
	if err != nil {
		return nil, err
	}
	var feed rssFeed
	if err := xml.Unmarshal(body, &feed); err != nil {
		return nil, fmt.Errorf("解析美联储 RSS 失败: %w", err)
	}
	cutoff := now.AddDate(0, 0, -14)
	out := make([]Event, 0, 8)
	for _, it := range feed.Channel.Items {
		title := strings.TrimSpace(it.Title)
		if title == "" {
			continue
		}
		pub := parseRSSDate(strings.TrimSpace(it.PubDate))
		if pub.IsZero() || pub.Before(cutoff) {
			continue
		}
		pub = pub.In(loc)
		key := strings.TrimSpace(it.GUID)
		if key == "" {
			key = strings.TrimSpace(it.Link)
		}
		if key == "" {
			key = title + "|" + pub.Format("2006-01-02")
		}
		h := sha256.Sum256([]byte(key))
		fullTitle := "[美联储官方] " + title
		note := strings.TrimSpace(it.Description)
		if note == title {
			note = "美联储官网发布的货币政策正式新闻稿（FOMC / 贴现率会议纪要等）。"
		}
		themes := tagThemes(fullTitle, note, "US", []string{"美债与利率", "黄金与贵金属", "港股与中概"}, rules)
		out = append(out, Event{
			ID:          "fed_" + hex.EncodeToString(h[:6]),
			Title:       fullTitle,
			Region:      "US",
			Kind:        kindPolicy,
			Source:      sourceFedRSS,
			ScheduledAt: pub.Format(time.RFC3339),
			Date:        pub.Format("2006-01-02"),
			Importance:  4,
			Actual:      "已发布",
			Themes:      themes,
			Note:        note,
			URL:         sanitizeHTTPS(it.Link),
		})
	}
	return out, nil
}

func (f *Fetcher) doGet(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", f.UserAgent)
	req.Header.Set("Accept", "application/json, application/xml, text/xml, */*")
	resp, err := f.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxFetchBytes))
}

func parseRSSDate(raw string) time.Time {
	for _, layout := range []string{
		time.RFC1123Z,
		time.RFC1123,
		"Mon, 2 Jan 2006 15:04:05 MST",
		"Mon, 2 Jan 2006 15:04:05 -0700",
		time.RFC3339,
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t
		}
	}
	return time.Time{}
}

func dedupFingerprint(ev Event) string {
	normTitle := strings.ToLower(strings.TrimSpace(ev.Title))
	return ev.Source + "|" + ev.Date + "|" + ev.Region + "|" + normTitle
}

// isCoveredByWSCN avoids adding redundant English ForexFactory alerts when WallstreetCN already has
// a high-impact event at nearly the exact same timestamp and country.
func isCoveredByWSCN(ff Event, existing []Event) bool {
	ft, err := time.Parse(time.RFC3339, ff.ScheduledAt)
	if err != nil {
		return false
	}
	for _, ev := range existing {
		if ev.Source != sourceWSCN || ev.Region != ff.Region {
			continue
		}
		et, err := time.Parse(time.RFC3339, ev.ScheduledAt)
		if err != nil {
			continue
		}
		diff := ft.Sub(et)
		if diff < 0 {
			diff = -diff
		}
		if diff <= 15*time.Minute {
			return true
		}
	}
	return false
}
