package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	errNotFound   = errors.New("未找到对应记录")
	errBadInput   = errors.New("参数无效")
	errCorrupt    = errors.New("数据文件损坏，拒绝覆盖以防数据丢失")
	dataFileName  = "macro-radar.json"
	retentionDays = 90
)

// Store manages atomic persistence and thread-safe queries over macro-radar.json.
type Store struct {
	mu   sync.RWMutex
	path string
	loc  *time.Location
	now  func() time.Time
	data Data
}

func openStore(dir string, loc *time.Location, nowFn func() time.Time) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("扩展数据目录为空")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if loc == nil {
		loc = time.Local
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	s := &Store{
		path: filepath.Join(dir, dataFileName),
		loc:  loc,
		now:  nowFn,
	}
	raw, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		s.data = seedInitialData(loc, nowFn())
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		var d Data
		if err := json.Unmarshal(raw, &d); err != nil {
			return nil, fmt.Errorf("%w: %v", errCorrupt, err)
		}
		if d.SchemaVersion == 0 {
			d.SchemaVersion = schemaVersion
		}
		if d.Sources == nil {
			d.Sources = map[string]SourceSync{}
		}
		if d.Markets == nil {
			d.Markets = map[string]MarketSeries{}
		}
		if len(d.ThemeRules) == 0 {
			d.ThemeRules = defaultThemeRules()
		}
		if !d.Seeded {
			seeded := seedInitialData(loc, nowFn())
			d.Seeded = true
			if len(d.RecurringRules) == 0 {
				d.RecurringRules = seeded.RecurringRules
			}
			if len(d.Events) == 0 {
				d.Events = seeded.Events
			}
		}
		materializeRecurring(&d, nowFn(), loc)
		s.data = d
		_ = s.saveLocked()
	}
	return s, nil
}

func (s *Store) today() time.Time {
	t := s.now().In(s.loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, s.loc)
}

func (s *Store) saveLocked() error {
	b, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp := s.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *Store) Snapshot() Data {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneData(s.data)
}

func cloneData(d Data) Data {
	out := d
	out.Events = make([]Event, len(d.Events))
	for i, ev := range d.Events {
		ev.Themes = append([]string(nil), ev.Themes...)
		out.Events[i] = ev
	}
	out.RecurringRules = make([]RecurringRule, len(d.RecurringRules))
	for i, r := range d.RecurringRules {
		r.Themes = append([]string(nil), r.Themes...)
		out.RecurringRules[i] = r
	}
	out.ThemeRules = make([]ThemeRule, len(d.ThemeRules))
	for i, tr := range d.ThemeRules {
		tr.Keywords = append([]string(nil), tr.Keywords...)
		out.ThemeRules[i] = tr
	}
	out.Sources = make(map[string]SourceSync, len(d.Sources))
	for k, v := range d.Sources {
		out.Sources[k] = v
	}
	out.Markets = make(map[string]MarketSeries, len(d.Markets))
	for k, v := range d.Markets {
		v.Points = append([]MarketPoint(nil), v.Points...)
		out.Markets[k] = v
	}
	return out
}

// MergeSynced merges freshly fetched events and market series while preserving
// custom/recurring events and user customizations (Pinned, Muted, Archived, Note, Impact overrides).
func (s *Store) MergeSynced(fetched []Event, markets map[string]MarketSeries, sourceStats map[string]SourceSync) (added int, updated int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().In(s.loc)
	stamp := now.Format(time.RFC3339)

	byID := make(map[string]int, len(s.data.Events))
	for i, ev := range s.data.Events {
		byID[ev.ID] = i
	}

	for _, incoming := range fetched {
		incoming.Region = normalizeRegionCode(incoming.Region)
		incoming.Kind = normalizeKind(incoming.Kind)
		incoming.URL = sanitizeHTTPS(incoming.URL)
		incoming.Themes = tagThemes(incoming.Title, incoming.Note, incoming.Region, incoming.Themes, s.data.ThemeRules)
		if incoming.UpdatedAt == "" {
			incoming.UpdatedAt = stamp
		}
		if idx, ok := byID[incoming.ID]; ok {
			cur := s.data.Events[idx]
			changed := cur.Actual != incoming.Actual ||
				cur.Forecast != incoming.Forecast ||
				cur.Previous != incoming.Previous ||
				cur.ScheduledAt != incoming.ScheduledAt ||
				cur.Title != incoming.Title ||
				cur.Importance != incoming.Importance
			// Preserve user overrides.
			incoming.Pinned = cur.Pinned
			incoming.Muted = cur.Muted
			incoming.Archived = cur.Archived
			incoming.USEquityImpact = cur.USEquityImpact
			incoming.USBondImpact = cur.USBondImpact
			incoming.GoldImpact = cur.GoldImpact
			incoming.HKEquityImpact = cur.HKEquityImpact
			incoming.AShareImpact = cur.AShareImpact
			if strings.TrimSpace(cur.ImpactNote) != "" {
				incoming.ImpactNote = cur.ImpactNote
			}
			if strings.TrimSpace(cur.Note) != "" {
				incoming.Note = cur.Note
			}
			// Keep any manually added themes too.
			incoming.Themes = tagThemes(incoming.Title, incoming.Note, incoming.Region, append(cur.Themes, incoming.Themes...), s.data.ThemeRules)
			s.data.Events[idx] = incoming
			if changed {
				updated++
			}
		} else {
			s.data.Events = append(s.data.Events, incoming)
			byID[incoming.ID] = len(s.data.Events) - 1
			added++
		}
	}

	// Ensure recurring rules stay materialized for upcoming months.
	materializeRecurring(&s.data, now, s.loc)

	// Prune stale unpinned synced events older than retentionDays.
	cutoff := now.AddDate(0, 0, -retentionDays)
	kept := s.data.Events[:0]
	for _, ev := range s.data.Events {
		if !ev.isCustomOrRecurring() && !ev.Pinned {
			st := ev.scheduledTime(s.loc)
			if !st.IsZero() && st.Before(cutoff) {
				continue
			}
		}
		kept = append(kept, ev)
	}
	s.data.Events = kept

	if s.data.Sources == nil {
		s.data.Sources = map[string]SourceSync{}
	}
	if s.data.Markets == nil {
		s.data.Markets = map[string]MarketSeries{}
	}
	for k, ms := range markets {
		if len(ms.Points) > 0 {
			s.data.Markets[k] = ms
		}
	}
	anySuccess := false
	for name, stat := range sourceStats {
		prev := s.data.Sources[name]
		if stat.LastSuccess == "" && prev.LastSuccess != "" {
			stat.LastSuccess = prev.LastSuccess
		}
		if stat.LastError == "" && stat.LastSuccess != "" {
			anySuccess = true
		}
		s.data.Sources[name] = stat
	}
	if anySuccess {
		s.data.LastSyncAt = stamp
	}

	return added, updated, s.saveLocked()
}

// CustomEventInput is used by both the UI form and the assistant local HTTP API.
type CustomEventInput struct {
	ID             string   `json:"id,omitempty"`
	Title          string   `json:"title,omitempty"`
	Date           string   `json:"date,omitempty"` // YYYY-MM-DD
	Time           string   `json:"time,omitempty"` // HH:MM optional
	AllDay         *bool    `json:"all_day,omitempty"`
	Region         string   `json:"region,omitempty"`
	Kind           string   `json:"kind,omitempty"`
	Importance     *int     `json:"importance,omitempty"`
	Actual         *string  `json:"actual,omitempty"`
	Forecast       *string  `json:"forecast,omitempty"`
	Previous       *string  `json:"previous,omitempty"`
	Unit           *string  `json:"unit,omitempty"`
	Themes         []string `json:"themes,omitempty"`
	Note           *string  `json:"note,omitempty"`
	URL            *string  `json:"url,omitempty"`
	Pinned         *bool    `json:"pinned,omitempty"`
	Muted          *bool    `json:"muted,omitempty"`
	Archived       *bool    `json:"archived,omitempty"`
	USEquityImpact *float64 `json:"us_equity_impact,omitempty"`
	USBondImpact   *float64 `json:"us_bond_impact,omitempty"`
	GoldImpact     *float64 `json:"gold_impact,omitempty"`
	HKEquityImpact *float64 `json:"hk_equity_impact,omitempty"`
	AShareImpact   *float64 `json:"a_share_impact,omitempty"`
	ImpactNote     *string  `json:"impact_note,omitempty"`
}

// UpsertEvent creates a custom event (when ID is empty) or updates an existing event (custom or synced).
func (s *Store) UpsertEvent(in CustomEventInput) (Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().In(s.loc)
	stamp := now.Format(time.RFC3339)

	idx := -1
	if strings.TrimSpace(in.ID) != "" {
		for i, ev := range s.data.Events {
			if ev.ID == strings.TrimSpace(in.ID) {
				idx = i
				break
			}
		}
	}

	var ev Event
	if idx >= 0 {
		ev = s.data.Events[idx]
	} else {
		title := strings.TrimSpace(in.Title)
		if title == "" {
			return Event{}, fmt.Errorf("%w: title 不能为空", errBadInput)
		}
		dateStr := strings.TrimSpace(in.Date)
		if _, err := time.ParseInLocation("2006-01-02", dateStr, s.loc); err != nil {
			return Event{}, fmt.Errorf("%w: date 必须为 YYYY-MM-DD", errBadInput)
		}
		ev = Event{
			ID:         newCustomEventID(title, dateStr),
			Source:     sourceCustom,
			Region:     "CN",
			Kind:       kindCatalyst,
			Importance: 3,
		}
	}

	if t := strings.TrimSpace(in.Title); t != "" {
		if len([]rune(t)) > 160 {
			return Event{}, fmt.Errorf("%w: title 长度不能超过 160 字", errBadInput)
		}
		ev.Title = t
	}
	if r := strings.TrimSpace(in.Region); r != "" {
		ev.Region = normalizeRegionCode(r)
	}
	if k := strings.TrimSpace(in.Kind); k != "" {
		ev.Kind = normalizeKind(k)
	}
	if in.Importance != nil {
		imp := *in.Importance
		if imp < 1 || imp > 4 {
			return Event{}, fmt.Errorf("%w: importance 必须为 1–4", errBadInput)
		}
		ev.Importance = imp
	}
	if strings.TrimSpace(in.Date) != "" {
		d, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(in.Date), s.loc)
		if err != nil {
			return Event{}, fmt.Errorf("%w: date 必须为 YYYY-MM-DD", errBadInput)
		}
		ev.Date = d.Format("2006-01-02")
		hour, minute := 9, 0
		allDay := true
		if tm := strings.TrimSpace(in.Time); tm != "" {
			parsed, err := time.Parse("15:04", tm)
			if err != nil {
				return Event{}, fmt.Errorf("%w: time 必须为 HH:MM", errBadInput)
			}
			hour, minute = parsed.Hour(), parsed.Minute()
			allDay = false
		} else if idx >= 0 && !ev.AllDay {
			old := ev.scheduledTime(s.loc)
			if !old.IsZero() {
				hour, minute = old.Hour(), old.Minute()
				allDay = false
			}
		}
		if in.AllDay != nil {
			allDay = *in.AllDay
		}
		ev.AllDay = allDay
		ev.ScheduledAt = time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, s.loc).Format(time.RFC3339)
	} else if strings.TrimSpace(in.Time) != "" && ev.Date != "" {
		d, _ := time.ParseInLocation("2006-01-02", ev.Date, s.loc)
		parsed, err := time.Parse("15:04", strings.TrimSpace(in.Time))
		if err != nil {
			return Event{}, fmt.Errorf("%w: time 必须为 HH:MM", errBadInput)
		}
		ev.AllDay = false
		ev.ScheduledAt = time.Date(d.Year(), d.Month(), d.Day(), parsed.Hour(), parsed.Minute(), 0, 0, s.loc).Format(time.RFC3339)
	} else if in.AllDay != nil {
		ev.AllDay = *in.AllDay
	}

	if in.Actual != nil {
		ev.Actual = strings.TrimSpace(*in.Actual)
	}
	if in.Forecast != nil {
		ev.Forecast = strings.TrimSpace(*in.Forecast)
	}
	if in.Previous != nil {
		ev.Previous = strings.TrimSpace(*in.Previous)
	}
	if in.Unit != nil {
		ev.Unit = strings.TrimSpace(*in.Unit)
	}
	if in.Note != nil {
		note := strings.TrimSpace(*in.Note)
		if len([]rune(note)) > 1200 {
			return Event{}, fmt.Errorf("%w: note 长度不能超过 1200 字", errBadInput)
		}
		ev.Note = note
	}
	if in.URL != nil {
		u := strings.TrimSpace(*in.URL)
		if u != "" && sanitizeHTTPS(u) == "" {
			return Event{}, fmt.Errorf("%w: url 必须为合法的 https:// 地址", errBadInput)
		}
		ev.URL = sanitizeHTTPS(u)
	}
	if in.Pinned != nil {
		ev.Pinned = *in.Pinned
	}
	if in.Muted != nil {
		ev.Muted = *in.Muted
	}
	if in.Archived != nil {
		ev.Archived = *in.Archived
	}
	if in.USEquityImpact != nil {
		v := clampImpact(*in.USEquityImpact)
		ev.USEquityImpact = &v
	}
	if in.USBondImpact != nil {
		v := clampImpact(*in.USBondImpact)
		ev.USBondImpact = &v
	}
	if in.GoldImpact != nil {
		v := clampImpact(*in.GoldImpact)
		ev.GoldImpact = &v
	}
	if in.HKEquityImpact != nil {
		v := clampImpact(*in.HKEquityImpact)
		ev.HKEquityImpact = &v
	}
	if in.AShareImpact != nil {
		v := clampImpact(*in.AShareImpact)
		ev.AShareImpact = &v
	}
	if in.ImpactNote != nil {
		ev.ImpactNote = strings.TrimSpace(*in.ImpactNote)
	}
	if in.Themes != nil {
		cleaned := make([]string, 0, len(in.Themes))
		for _, t := range in.Themes {
			t = strings.TrimSpace(t)
			if t != "" && !slices.Contains(cleaned, t) {
				cleaned = append(cleaned, t)
			}
		}
		ev.Themes = cleaned
	} else {
		ev.Themes = tagThemes(ev.Title, ev.Note, ev.Region, ev.Themes, s.data.ThemeRules)
	}
	ev.UpdatedAt = stamp

	if idx >= 0 {
		s.data.Events[idx] = ev
	} else {
		s.data.Events = append(s.data.Events, ev)
	}
	if err := s.saveLocked(); err != nil {
		return Event{}, err
	}
	return ev, nil
}

// MutateEvent applies a small mutation (pin/mute/archive) by ID.
func (s *Store) MutateEvent(id string, fn func(*Event)) (Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Events {
		if s.data.Events[i].ID == id {
			fn(&s.data.Events[i])
			s.data.Events[i].UpdatedAt = s.now().In(s.loc).Format(time.RFC3339)
			ev := s.data.Events[i]
			if err := s.saveLocked(); err != nil {
				return Event{}, err
			}
			return ev, nil
		}
	}
	return Event{}, errNotFound
}

// UpsertRecurring creates or updates a monthly recurring subscription rule and materializes it.
func (s *Store) UpsertRecurring(r RecurringRule) (RecurringRule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	r.ID = strings.TrimSpace(r.ID)
	r.Title = strings.TrimSpace(r.Title)
	if r.Title == "" && r.ID == "" {
		return RecurringRule{}, fmt.Errorf("%w: title 不能为空", errBadInput)
	}
	idx := -1
	if r.ID != "" {
		for i, cur := range s.data.RecurringRules {
			if cur.ID == r.ID {
				idx = i
				break
			}
		}
	}
	if idx >= 0 {
		cur := s.data.RecurringRules[idx]
		if r.Title != "" {
			cur.Title = r.Title
		}
		if r.Region != "" {
			cur.Region = normalizeRegionCode(r.Region)
		}
		if r.Kind != "" {
			cur.Kind = normalizeKind(r.Kind)
		}
		if r.Importance >= 1 && r.Importance <= 4 {
			cur.Importance = r.Importance
		}
		if r.DayOfMonth != 0 {
			cur.DayOfMonth = r.DayOfMonth
		}
		if r.Note != "" {
			cur.Note = strings.TrimSpace(r.Note)
		}
		if len(r.Themes) > 0 {
			cur.Themes = r.Themes
		}
		cur.Enabled = r.Enabled
		s.data.RecurringRules[idx] = cur
		r = cur
	} else {
		if r.ID == "" {
			r.ID = slugID(r.Title)
		}
		if r.Region == "" {
			r.Region = "CN"
		} else {
			r.Region = normalizeRegionCode(r.Region)
		}
		r.Kind = normalizeKind(r.Kind)
		if r.Importance < 1 || r.Importance > 4 {
			r.Importance = 3
		}
		if r.DayOfMonth == 0 {
			r.DayOfMonth = 1
		}
		if r.Hour == 0 && r.Minute == 0 {
			r.Hour = 9
		}
		r.Themes = tagThemes(r.Title, r.Note, r.Region, r.Themes, s.data.ThemeRules)
		s.data.RecurringRules = append(s.data.RecurringRules, r)
	}

	materializeRecurring(&s.data, s.now(), s.loc)
	if err := s.saveLocked(); err != nil {
		return RecurringRule{}, err
	}
	return r, nil
}

func (s *Store) ToggleRecurring(id string) (RecurringRule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.RecurringRules {
		if s.data.RecurringRules[i].ID == id {
			s.data.RecurringRules[i].Enabled = !s.data.RecurringRules[i].Enabled
			r := s.data.RecurringRules[i]
			if r.Enabled {
				materializeRecurring(&s.data, s.now(), s.loc)
			}
			if err := s.saveLocked(); err != nil {
				return RecurringRule{}, err
			}
			return r, nil
		}
	}
	return RecurringRule{}, errNotFound
}

func (s *Store) GetEvent(id string) (Event, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, ev := range s.data.Events {
		if ev.ID == id {
			ev.Themes = append([]string(nil), ev.Themes...)
			return ev, true
		}
	}
	return Event{}, false
}

// QueryEvents returns filtered events sorted chronologically (or reverse chronological for ReleasesOnly).
func queryEvents(d Data, cfg Config, now time.Time, loc *time.Location, f EventFilter) []Event {
	if loc == nil {
		loc = time.Local
	}
	localNow := now.In(loc)
	todayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)

	var from, to time.Time
	if f.ReleasesOnly {
		pastDays := f.PastDays
		if pastDays <= 0 {
			pastDays = 7
		}
		from = todayStart.AddDate(0, 0, -pastDays)
		to = localNow.Add(6 * time.Hour)
	} else {
		if f.IncludePast {
			pastDays := f.PastDays
			if pastDays <= 0 {
				pastDays = 7
			}
			from = todayStart.AddDate(0, 0, -pastDays)
		} else {
			from = todayStart
		}
		if f.Days > 0 {
			to = todayStart.AddDate(0, 0, f.Days+1)
		}
	}

	regionFilter := normalizeRegionCode(f.Region)
	themeFilter := strings.TrimSpace(f.Theme)
	kindFilter := strings.TrimSpace(f.Kind)
	sourceFilter := strings.TrimSpace(f.Source)
	q := strings.ToLower(strings.TrimSpace(f.Query))

	out := make([]Event, 0, 32)
	for _, ev := range d.Events {
		if !f.WithArchived && ev.Archived {
			continue
		}
		st := ev.scheduledTime(loc)
		if !from.IsZero() && st.Before(from) {
			continue
		}
		if !to.IsZero() && !st.Before(to) {
			continue
		}
		if regionFilter != "" && ev.Region != regionFilter {
			continue
		}
		if kindFilter != "" && ev.Kind != normalizeKind(kindFilter) {
			continue
		}
		if sourceFilter != "" && ev.Source != sourceFilter {
			continue
		}
		if f.MinImportance > 0 && ev.Importance < f.MinImportance && !ev.Pinned {
			continue
		}
		if f.WatchOnly && !ev.Pinned && !cfg.matchesWatchTheme(ev.Themes) {
			continue
		}
		if f.CustomOnly && !ev.isCustomOrRecurring() {
			continue
		}
		if f.ReleasesOnly && !(ev.hasActual() || ev.Source == sourceFedRSS) {
			continue
		}
		if themeFilter != "" && !slices.Contains(ev.Themes, themeFilter) {
			continue
		}
		if q != "" {
			blob := strings.ToLower(ev.Title + " " + ev.Note + " " + regionLabel(ev.Region) + " " + strings.Join(ev.Themes, " "))
			if !strings.Contains(blob, q) {
				continue
			}
		}
		out = append(out, ev)
	}

	sort.SliceStable(out, func(i, j int) bool {
		ti := out[i].scheduledTime(loc)
		tj := out[j].scheduledTime(loc)
		if f.ReleasesOnly {
			if !ti.Equal(tj) {
				return ti.After(tj)
			}
		} else {
			if !ti.Equal(tj) {
				return ti.Before(tj)
			}
		}
		if out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		if out[i].Importance != out[j].Importance {
			return out[i].Importance > out[j].Importance
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func summarizeData(d Data, cfg Config, now time.Time, loc *time.Location) Summary {
	if loc == nil {
		loc = time.Local
	}
	localNow := now.In(loc)
	todayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)

	sum := Summary{
		NextFocusDays: -1,
		LastSyncAt:    d.LastSyncAt,
		Sources:       d.Sources,
	}
	for _, r := range d.RecurringRules {
		if r.Enabled {
			sum.ActiveRecurring++
		}
	}

	up7 := queryEvents(d, cfg, now, loc, EventFilter{Days: 7})
	up30 := queryEvents(d, cfg, now, loc, EventFilter{Days: 30})
	rel := queryEvents(d, cfg, now, loc, EventFilter{ReleasesOnly: true, PastDays: 3})

	sum.Upcoming7dCount = len(up7)
	sum.Upcoming30dCount = len(up30)
	sum.RecentReleaseCount = len(rel)

	for _, ev := range d.Events {
		if ev.Archived {
			continue
		}
		sum.TotalActive++
		if ev.isCustomOrRecurring() {
			sum.CustomCatalystCount++
		}
	}
	for _, ev := range up7 {
		if ev.Importance >= 3 || ev.Pinned {
			sum.Upcoming7dHighCount++
		}
	}
	for _, ev := range up30 {
		if ev.Pinned || cfg.matchesWatchTheme(ev.Themes) {
			sum.PortfolioMatchCount++
		}
	}

	// Find the nearest upcoming high-impact / portfolio-relevant focus event.
	for _, ev := range up30 {
		if ev.Muted {
			continue
		}
		if ev.Importance >= 3 || ev.Pinned || cfg.matchesWatchTheme(ev.Themes) {
			st := ev.scheduledTime(loc)
			if st.Before(localNow.Add(-2 * time.Hour)) {
				continue
			}
			evDay := time.Date(st.Year(), st.Month(), st.Day(), 0, 0, 0, 0, loc)
			sum.NextFocusTitle = ev.Title
			sum.NextFocusDate = ev.Date
			sum.NextFocusDays = int(evDay.Sub(todayStart).Hours() / 24)
			break
		}
	}
	return sum
}

func daysBetween(todayStart, target time.Time, loc *time.Location) int {
	t := target.In(loc)
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	return int(day.Sub(todayStart).Hours() / 24)
}

func formatNumbers(ev Event) string {
	parts := make([]string, 0, 3)
	unit := ev.Unit
	if ev.hasActual() {
		parts = append(parts, "实际 "+ev.Actual+unit)
	}
	if s := strings.TrimSpace(ev.Forecast); s != "" && s != "-" {
		parts = append(parts, "预期 "+s+unit)
	}
	if s := strings.TrimSpace(ev.Previous); s != "" && s != "-" {
		parts = append(parts, "前值 "+s+unit)
	}
	return strings.Join(parts, " · ")
}

func sanitizeHTTPS(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}
	return u.String()
}

func newCustomEventID(title, date string) string {
	h := sha256.Sum256([]byte(date + "|" + title))
	return "custom_" + hex.EncodeToString(h[:6])
}

func slugID(title string) string {
	h := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(title))))
	return "rule_" + hex.EncodeToString(h[:5])
}

func sanitizeSnakeID(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	prevUnderscore := false
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevUnderscore = false
		} else if !prevUnderscore {
			b.WriteByte('_')
			prevUnderscore = true
		}
	}
	res := strings.Trim(b.String(), "_")
	if res == "" {
		return "item"
	}
	return res
}
