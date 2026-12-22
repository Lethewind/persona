package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/local"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/market"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/series"
)

const (
	storeDirectory = local.Directory

	maxPriceHistories   = 2_000
	maxPlaytimeDays     = 400
	maxPlaytimeAccounts = 16
	maxBacklogEntries   = 2_000
	maxBacklogNoteRunes = 240
	maxBacklogTags      = 8
	maxBacklogTagRunes  = 32
	maxBacklogRating    = 5
	maxAchievementPins  = 5
	maxEventCursors     = 5_000
	eventCursorTTL      = 90 * 24 * time.Hour
)

type steamStores struct {
	prices   *PriceHistoryStore
	playtime *PlaytimeSnapshotStore
	cursors  *EventCursorStore
	targets  *WishlistTargetStore
	topics   *GameTopicStore
}

func newSteamStores(dataDir string) steamStores {
	return steamStores{
		prices:   NewPriceHistoryStore(dataDir),
		playtime: NewPlaytimeSnapshotStore(dataDir),
		cursors:  NewEventCursorStore(dataDir),
		targets:  NewWishlistTargetStore(dataDir),
		topics:   NewGameTopicStore(dataDir),
	}
}

func trimOldest[K cmp.Ordered, T any](entries map[K]T, limit int, at func(T) time.Time) {
	extra := len(entries) - limit
	if extra <= 0 {
		return
	}
	keys := slices.SortedFunc(maps.Keys(entries), func(a, b K) int {
		if order := at(entries[a]).Compare(at(entries[b])); order != 0 {
			return order
		}
		return cmp.Compare(a, b)
	})
	for _, key := range keys[:extra] {
		delete(entries, key)
	}
}

type PriceHistoryStore struct{ file *local.File[PriceHistory] }

func NewPriceHistoryStore(dataDir string) *PriceHistoryStore {
	return &PriceHistoryStore{local.New[PriceHistory](dataDir, "prices")}
}

func priceScope(steamID, country string) (string, error) {
	country = strings.ToUpper(strings.TrimSpace(country))
	if !validSteamID(steamID) || !validCountryCode(country) {
		return "", errors.New("price history requires a SteamID64 and a Store country code")
	}
	return steamID + "/" + country + "/", nil
}

// Observe records all valid quotes from one fetch in a single update.
func (s *PriceHistoryStore) Observe(steamID, country string, at time.Time, prices map[uint32]PriceQuote) error {
	scope, err := priceScope(steamID, country)
	if err != nil {
		return err
	}
	at = at.UTC()
	if !series.ValidTime(at) {
		return errors.New("price observation requires a timestamp")
	}
	for appID, price := range prices {
		if appID == 0 || !market.ValidCurrency(price.Currency) || price.DiscountPercent < 0 || price.DiscountPercent > 100 {
			return errors.New("invalid Steam price observation")
		}
	}
	if len(prices) == 0 {
		return nil
	}
	return s.file.Update(func(entries map[string]PriceHistory) (bool, error) {
		changed := false
		for appID, price := range prices {
			key := scope + appIDText(appID)
			history := entries[key]
			if history.Observe(PriceSample{PriceQuote: price, At: at}) {
				entries[key] = history
				changed = true
			}
		}
		trimOldest(entries, maxPriceHistories, func(h PriceHistory) time.Time { return h.Latest.At })
		return changed, nil
	})
}

// Histories returns the available histories for the requested AppIDs with one read.
func (s *PriceHistoryStore) Histories(steamID, country string, appIDs ...uint32) (map[uint32]PriceHistory, error) {
	scope, err := priceScope(steamID, country)
	if err != nil {
		return nil, err
	}
	out := make(map[uint32]PriceHistory)
	err = s.file.View(func(entries map[string]PriceHistory) {
		for _, appID := range appIDs {
			if history, ok := entries[scope+appIDText(appID)]; ok {
				history.Samples = slices.Clone(history.Samples)
				out[appID] = history
			}
		}
	})
	return out, err
}

func wishlistQuotes(list *wishList) map[uint32]PriceQuote {
	quotes := make(map[uint32]PriceQuote, len(list.Items))
	for _, item := range list.Items {
		if item.PriceChecked && item.Price != nil {
			quotes[item.AppID] = PriceQuote{
				Currency: item.Price.Currency, Final: item.Price.Final, DiscountPercent: item.Price.DiscountPercent,
			}
		}
	}
	return quotes
}

// PlaytimeSnapshot holds library-wide minutes and counts from a complete library observation.
type PlaytimeSnapshot struct {
	At             time.Time `json:"at"`
	TotalMinutes   uint64    `json:"total_minutes"`
	TwoWeekMinutes uint64    `json:"two_week_minutes"`
	OwnedGames     uint32    `json:"owned_games"`
	UnplayedGames  uint32    `json:"unplayed_games"`
}

func snapshotPlaytime(list *gameList, at time.Time) PlaytimeSnapshot {
	snapshot := PlaytimeSnapshot{At: at, OwnedGames: uint32(list.Total)}
	for _, game := range list.Games {
		snapshot.TotalMinutes += uint64(game.PlaytimeForever)
		snapshot.TwoWeekMinutes += uint64(game.Playtime2Weeks)
		if game.PlaytimeForever == 0 {
			snapshot.UnplayedGames++
		}
	}
	return snapshot
}

type PlaytimeSnapshotStore struct {
	file   *local.File[[]PlaytimeSnapshot]
	recaps *local.File[[]recapSnapshot]
}

func NewPlaytimeSnapshotStore(dataDir string) *PlaytimeSnapshotStore {
	return &PlaytimeSnapshotStore{
		file:   local.New[[]PlaytimeSnapshot](dataDir, "playtime"),
		recaps: local.New[[]recapSnapshot](dataDir, "playtime-recap"),
	}
}

// Record keeps one snapshot per UTC day within 400 days of the latest observation.
func (s *PlaytimeSnapshotStore) Record(steamID string, snapshot PlaytimeSnapshot) error {
	snapshot.At = snapshot.At.UTC()
	if !validSteamID(steamID) || !series.ValidTime(snapshot.At) || snapshot.UnplayedGames > snapshot.OwnedGames {
		return errors.New("invalid Steam playtime snapshot")
	}
	return s.file.Update(func(entries map[string][]PlaytimeSnapshot) (bool, error) {
		history, changed := series.PutDaily(entries[steamID], snapshot, func(p PlaytimeSnapshot) time.Time { return p.At })
		if !changed {
			return false, nil
		}
		cutoff := series.UTCDay(history[len(history)-1].At).AddDate(0, 0, 1-maxPlaytimeDays)
		first, _ := slices.BinarySearchFunc(history, cutoff, func(p PlaytimeSnapshot, day time.Time) int {
			return series.UTCDay(p.At).Compare(day)
		})
		entries[steamID] = slices.Delete(history, 0, first)
		trimOldest(entries, maxPlaytimeAccounts, func(history []PlaytimeSnapshot) time.Time {
			if len(history) == 0 {
				return time.Time{}
			}
			return history[len(history)-1].At
		})
		return true, nil
	})
}

// History returns daily snapshots ordered from oldest to newest.
func (s *PlaytimeSnapshotStore) History(steamID string) ([]PlaytimeSnapshot, error) {
	if !validSteamID(steamID) {
		return nil, errors.New("playtime history requires a SteamID64")
	}
	var out []PlaytimeSnapshot
	err := s.file.View(func(entries map[string][]PlaytimeSnapshot) { out = slices.Clone(entries[steamID]) })
	return out, err
}

// RecapHistory returns saved per-game recap snapshots ordered from oldest to newest without mutating disk state.
func (s *PlaytimeSnapshotStore) RecapHistory(steamID string) ([]recapSnapshot, error) {
	if !validSteamID(steamID) {
		return nil, errors.New("playtime recap history requires a SteamID64")
	}
	var out []recapSnapshot
	err := s.recaps.View(func(entries map[string][]recapSnapshot) { out = slices.Clone(entries[steamID]) })
	return out, err
}

type recapSnapshot struct {
	At       time.Time                `json:"at"`
	Minutes  map[uint32]uint32        `json:"minutes"`
	Statuses map[uint32]BacklogStatus `json:"statuses"`
}

// All calendar recap periods start at a month boundary. Keep each month's first
// observed day and the latest observed day, in a separate file so overview reads
// keep using the small aggregate history. The first recap on a UTC day writes once.
func (s *PlaytimeSnapshotStore) observeRecap(id string, current recapSnapshot) ([]recapSnapshot, error) {
	var history []recapSnapshot
	err := s.recaps.Update(func(entries map[string][]recapSnapshot) (bool, error) {
		prior := entries[id]
		cutoff := series.UTCDay(current.At).AddDate(0, 0, 1-maxPlaytimeDays)
		first := slices.IndexFunc(prior, func(p recapSnapshot) bool { return !p.At.Before(cutoff) })
		if first >= 0 {
			prior = prior[first:]
		} else {
			prior = nil
		}
		history = prior
		n := len(prior)
		if n > 0 && !series.UTCDay(current.At).After(series.UTCDay(prior[n-1].At)) {
			return false, nil
		}
		if n > 1 && monthStart(prior[n-2].At).Equal(monthStart(prior[n-1].At)) {
			prior = prior[:n-1]
		}
		entries[id] = append(slices.Clone(prior), current)
		trimRecapHistory(entries)
		return true, nil
	})
	return history, err
}

func trimRecapHistory(entries map[string][]recapSnapshot) {
	latest := func(history []recapSnapshot) time.Time {
		if len(history) == 0 {
			return time.Time{}
		}
		return history[len(history)-1].At
	}
	trimOldest(entries, maxPlaytimeAccounts, latest)
	// Budget the JSON cost at up to 26 bytes for each integer item or status.
	// This leaves room for the enclosing records within the 16 MiB store limit.
	const maxItems = 600_000
	costs := make(map[string]int, len(entries))
	total := 0
	for id, history := range entries {
		for _, p := range history {
			costs[id] += len(p.Minutes) + len(p.Statuses)
		}
		total += costs[id]
	}
	for total > maxItems {
		oldest := slices.MinFunc(slices.Collect(maps.Keys(entries)), func(a, b string) int {
			if order := latest(entries[a]).Compare(latest(entries[b])); order != 0 {
				return order
			}
			return cmp.Compare(a, b)
		})
		total -= costs[oldest]
		delete(entries, oldest)
	}
}

type BacklogStatus string

const (
	BacklogUnplayed  BacklogStatus = "unplayed"
	BacklogPlaying   BacklogStatus = "playing"
	BacklogQueued    BacklogStatus = "queued"
	BacklogPaused    BacklogStatus = "paused"
	BacklogCompleted BacklogStatus = "completed"
	BacklogDropped   BacklogStatus = "dropped"
)

var backlogStatuses = [...]BacklogStatus{
	BacklogUnplayed, BacklogPlaying, BacklogQueued, BacklogPaused, BacklogCompleted, BacklogDropped,
}

type BacklogEntry struct {
	Status             BacklogStatus `json:"status,omitempty"`
	Rating             int           `json:"rating,omitempty"`
	Note               string        `json:"note,omitempty"`
	Tags               []string      `json:"tags,omitempty"`
	PinnedAchievements []string      `json:"pinned_achievements,omitempty"`
	UpdatedAt          time.Time     `json:"updated_at,omitzero"`
}

func (entry BacklogEntry) hasAnnotation() bool {
	return entry.Status != "" || entry.Rating != 0 || entry.Note != "" || len(entry.Tags) != 0
}

func (entry BacklogEntry) clone() BacklogEntry {
	entry.Tags = slices.Clone(entry.Tags)
	entry.PinnedAchievements = slices.Clone(entry.PinnedAchievements)
	return entry
}

// BacklogStore writes personal annotations to the extension's local data directory.
type BacklogStore struct{ file *local.File[BacklogEntry] }

func NewBacklogStore(dataDir string) *BacklogStore {
	return &BacklogStore{local.New[BacklogEntry](dataDir, "backlog")}
}

func backlogKey(steamID string, appID uint32) (string, error) {
	if !validSteamID(steamID) || appID == 0 {
		return "", errors.New("backlog requires a SteamID64 and AppID")
	}
	return steamID + "/" + appIDText(appID), nil
}

var errAchievementPinLimit = errors.New("too many pinned achievements")

func validateBacklogEntry(entry BacklogEntry) error {
	if len(entry.PinnedAchievements) > maxAchievementPins {
		return errAchievementPinLimit
	}
	for index, name := range entry.PinnedAchievements {
		if !validAchievementID(name) || slices.Contains(entry.PinnedAchievements[:index], name) {
			return errors.New("invalid or duplicate achievement name")
		}
	}
	if entry.Status != "" && !slices.Contains(backlogStatuses[:], entry.Status) {
		return errors.New("invalid Steam backlog status")
	}
	if entry.Rating < 0 || entry.Rating > maxBacklogRating {
		return errors.New("Steam rating must be an integer from 1 to 5, or 0 to clear it")
	}
	if !utf8.ValidString(entry.Note) || utf8.RuneCountInString(entry.Note) > maxBacklogNoteRunes {
		return fmt.Errorf("backlog note must use valid UTF-8 and at most %d characters", maxBacklogNoteRunes)
	}
	if len(entry.Tags) > maxBacklogTags {
		return fmt.Errorf("backlog allows at most %d tags", maxBacklogTags)
	}
	for _, tag := range entry.Tags {
		if strings.TrimSpace(tag) == "" || !utf8.ValidString(tag) || utf8.RuneCountInString(tag) > maxBacklogTagRunes {
			return fmt.Errorf("backlog tags must be nonblank UTF-8 strings up to %d characters", maxBacklogTagRunes)
		}
	}
	if !entry.UpdatedAt.IsZero() && !series.ValidTime(entry.UpdatedAt) {
		return errors.New("backlog updated timestamp must be valid")
	}
	return nil
}

func (s *BacklogStore) Set(steamID string, appID uint32, entry BacklogEntry) error {
	if err := validateBacklogEntry(entry); err != nil {
		return err
	}
	return s.edit(steamID, appID, func(BacklogEntry) (*BacklogEntry, error) { return &entry, nil })
}

// edit applies a partial change against the latest entry under the store's writer lock.
// Returning a nil or empty entry clears the annotation.
func (s *BacklogStore) edit(steamID string, appID uint32, change func(BacklogEntry) (*BacklogEntry, error)) error {
	key, err := backlogKey(steamID, appID)
	if err != nil {
		return err
	}
	return s.file.Update(func(entries map[string]BacklogEntry) (bool, error) {
		current, exists := entries[key]
		next, err := change(current.clone())
		if err != nil {
			return false, err
		}
		if next == nil || !next.hasAnnotation() && len(next.PinnedAchievements) == 0 {
			delete(entries, key)
			return exists, nil
		}
		if err := validateBacklogEntry(*next); err != nil {
			return false, err
		}
		if !exists && len(entries) >= maxBacklogEntries {
			return false, errors.New("Steam backlog store is full")
		}
		entry := next.clone()
		if !entry.UpdatedAt.IsZero() {
			entry.UpdatedAt = entry.UpdatedAt.UTC()
		}
		entries[key] = entry
		return true, nil
	})
}

func (s *BacklogStore) Get(steamID string, appID uint32) (BacklogEntry, bool, error) {
	key, err := backlogKey(steamID, appID)
	if err != nil {
		return BacklogEntry{}, false, err
	}
	var entry BacklogEntry
	var exists bool
	err = s.file.View(func(entries map[string]BacklogEntry) {
		entry, exists = entries[key]
		entry = entry.clone()
	})
	return entry, exists, err
}

func (s *BacklogStore) List(steamID string) (map[uint32]BacklogEntry, error) {
	if !validSteamID(steamID) {
		return nil, errors.New("backlog requires a SteamID64")
	}
	out := make(map[uint32]BacklogEntry)
	err := s.file.View(func(entries map[string]BacklogEntry) {
		for key, entry := range entries {
			if id, ok := strings.CutPrefix(key, steamID+"/"); ok {
				if appID, err := strconv.ParseUint(id, 10, 32); err == nil && appID != 0 {
					out[uint32(appID)] = entry.clone()
				}
			}
		}
	})
	return out, err
}

func (s *BacklogStore) Delete(steamID string, appID uint32) error {
	return s.edit(steamID, appID, func(BacklogEntry) (*BacklogEntry, error) { return nil, nil })
}

// EventCursor identifies a successful delivery. Window can be a sale window or an update version.
type EventCursor struct {
	Window string
	SentAt time.Time
}

type eventCursorRecord struct {
	SentAt   time.Time           `json:"sent_at,omitzero"`
	SeenAt   time.Time           `json:"seen_at,omitzero"`
	Delivery *wishlistDelivery   `json:"delivery,omitempty"`
	Wishlist *wishlistWatchState `json:"wishlist,omitempty"`
}

func (r *eventCursorRecord) UnmarshalJSON(raw []byte) error {
	// Slice 4 stored only the delivery timestamp under each cursor key.
	if len(raw) > 0 && raw[0] == '"' {
		return json.Unmarshal(raw, &r.SentAt)
	}
	type record eventCursorRecord
	return json.Unmarshal(raw, (*record)(r))
}

func (r eventCursorRecord) lastSeen() time.Time {
	if r.SeenAt.After(r.SentAt) {
		return r.SeenAt
	}
	return r.SentAt
}

type EventCursorStore struct {
	file *local.File[eventCursorRecord]
}

func NewEventCursorStore(dataDir string) *EventCursorStore {
	return &EventCursorStore{local.New[eventCursorRecord](dataDir, "events")}
}

func eventCursorKey(steamID, kind, dedupKey, window string) (string, error) {
	if !validSteamID(steamID) || kind == "" || len(kind) > 64 || dedupKey == "" || len(dedupKey) > 256 || len(window) > 128 {
		return "", errors.New("invalid Steam event cursor key")
	}
	for _, part := range []string{kind, dedupKey, window} {
		if !utf8.ValidString(part) || strings.ContainsRune(part, 0) {
			return "", errors.New("invalid Steam event cursor key")
		}
	}
	return strings.Join([]string{steamID, kind, dedupKey, window}, "\x00"), nil
}

// Lookup returns a still-active delivery for the requested window or version. An empty window
// represents an event deduplicated by key alone.
func (s *EventCursorStore) Lookup(steamID, kind, dedupKey, window string, now time.Time) (EventCursor, bool, error) {
	key, err := eventCursorKey(steamID, kind, dedupKey, window)
	if err != nil {
		return EventCursor{}, false, err
	}
	var cursor EventCursor
	var seen bool
	err = s.file.View(func(entries map[string]eventCursorRecord) {
		if record, ok := entries[key]; ok && now.Before(record.lastSeen().Add(eventCursorTTL)) {
			cursor, seen = EventCursor{Window: window, SentAt: record.SentAt}, true
		}
	})
	return cursor, seen, err
}

// MarkSent records a delivery and removes expired cursors using its timestamp as the clock.
func (s *EventCursorStore) MarkSent(steamID, kind, dedupKey string, cursor EventCursor) error {
	key, err := eventCursorKey(steamID, kind, dedupKey, cursor.Window)
	if err != nil {
		return err
	}
	at := cursor.SentAt.UTC()
	if !series.ValidTime(at) {
		return errors.New("Steam event cursor requires a sent timestamp")
	}
	return s.file.Update(func(entries map[string]eventCursorRecord) (bool, error) {
		changed := pruneEventCursors(entries, at)
		record := entries[key]
		if !at.After(record.SentAt) {
			return changed, nil
		}
		record.SentAt = at
		entries[key] = record
		trimOldest(entries, maxEventCursors, eventCursorRecord.lastSeen)
		return true, nil
	})
}

// Prune removes deliveries whose deduplication TTL has elapsed.
func (s *EventCursorStore) Prune(now time.Time) error {
	return s.file.Update(func(entries map[string]eventCursorRecord) (bool, error) {
		return pruneEventCursors(entries, now), nil
	})
}

func pruneEventCursors(entries map[string]eventCursorRecord, now time.Time) bool {
	changed := false
	for key, record := range entries {
		if !now.Before(record.lastSeen().Add(eventCursorTTL)) {
			delete(entries, key)
			changed = true
		} else if record.Delivery != nil && !now.Before(record.Delivery.Until) {
			record.Delivery = nil
			entries[key] = record
			changed = true
		}
	}
	return changed
}
