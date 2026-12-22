package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/local"
)

const (
	topicSnapshotName     = "game-topics"
	topicContextKey       = "active"
	mahjongStatsKey       = "mahjong"
	maxGameTopics         = 64
	maxGameTopicBytes     = 128 << 10
	maxTopicSections      = 24
	maxTopicTables        = 16
	maxTopicDrills        = 48
	maxTopicSources       = 32
	maxTopicRows          = 250
	maxTopicColumns       = 12
	maxTopicTags          = 12
	maxTopicModules       = 8
	maxTopicChoices       = 8
	maxTopicMarkdownRunes = 10_000
	maxTopicTitleRunes    = 160
	maxTopicIDRunes       = 64
	maxMahjongMisses      = 20
)

type GameTopic struct {
	AppID            uint32                   `json:"appid"`
	GameName         string                   `json:"game_name"`
	Subtitle         string                   `json:"subtitle,omitempty"`
	Tags             []string                 `json:"tags,omitempty"`
	UpdatedAt        time.Time                `json:"updated_at"`
	LastSectionID    string                   `json:"last_section_id,omitempty"`
	LastReadAt       time.Time                `json:"last_read_at,omitempty,omitzero"`
	Pinned           bool                     `json:"pinned,omitempty"`
	LastSyncedNewsAt int64                    `json:"last_synced_news_at,omitempty"`
	Modules          []string                 `json:"modules,omitempty"`
	Sections         []TopicSection           `json:"sections,omitempty"`
	Tables           []TopicTable             `json:"tables,omitempty"`
	Drills           []TopicDrill             `json:"drills,omitempty"`
	DrillStats       map[string]DrillProgress `json:"drill_stats,omitempty"`
	Sources          []TopicSource            `json:"sources,omitempty"`
}

type TopicSection struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Kind      string    `json:"kind"`
	Markdown  string    `json:"markdown"`
	UpdatedAt time.Time `json:"updated_at"`
}

type TopicTable struct {
	ID      string     `json:"id"`
	Title   string     `json:"title"`
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
	Tags    []string   `json:"tags,omitempty"`
}

type TopicDrill struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Prompt      string   `json:"prompt"`
	Choices     []string `json:"choices"`
	AnswerIndex int      `json:"answer_index"`
	Explanation string   `json:"explanation,omitempty"`
	Difficulty  string   `json:"difficulty,omitempty"`
}

type DrillProgress struct {
	Attempts      int       `json:"attempts"`
	Correct       int       `json:"correct"`
	LastAttemptAt time.Time `json:"last_attempt_at"`
}

type TopicSource struct {
	Title string `json:"title"`
	URL   string `json:"url"`
	Note  string `json:"note,omitempty"`
}

type ActiveTopicContext struct {
	Kind            string    `json:"kind"`
	AppID           uint32    `json:"appid,omitempty"`
	GameName        string    `json:"game_name,omitempty"`
	HandCode        string    `json:"hand_code,omitempty"`
	AnalysisSummary string    `json:"analysis_summary,omitempty"`
	Notes           string    `json:"notes,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type MahjongPracticeStats struct {
	TotalAttempts     int      `json:"total_attempts"`
	OptimalHits       int      `json:"optimal_hits"`
	CurrentStreak     int      `json:"current_streak"`
	BestStreak        int      `json:"best_streak"`
	RecentMissedHands []string `json:"recent_missed_hands,omitempty"`
}

// GameTopicUpdate merges entries by ID (sources by URL) and adds modules.
// Omitted fields keep their values on merge. Replace starts with empty content.
type GameTopicUpdate struct {
	AppID            uint32         `json:"appid"`
	Replace          bool           `json:"replace"`
	GameName         *string        `json:"game_name"`
	Subtitle         *string        `json:"subtitle"`
	Tags             []string       `json:"tags"`
	LastSyncedNewsAt *int64         `json:"last_synced_news_at"`
	Modules          []string       `json:"modules"`
	Sections         []TopicSection `json:"sections"`
	Tables           []TopicTable   `json:"tables"`
	Drills           []TopicDrill   `json:"drills"`
	Sources          []TopicSource  `json:"sources"`
}

type GameTopicSummary struct {
	LastSectionTitle string    `json:"-"`
	LastReadAt       time.Time `json:"last_read_at,omitempty,omitzero"`
	Pinned           bool      `json:"pinned,omitempty"`
	AppID            uint32    `json:"appid"`
	GameName         string    `json:"game_name"`
	Subtitle         string    `json:"subtitle,omitempty"`
	UpdatedAt        time.Time `json:"updated_at"`
	Sections         int       `json:"sections"`
	Tables           int       `json:"tables"`
	Drills           int       `json:"drills"`
	Modules          int       `json:"modules"`
}

// Topics use decimal AppIDs, with two reserved keys for the handoff and trainer.
type gameTopicRecord struct {
	Topic   *GameTopic            `json:"topic,omitempty"`
	Context *ActiveTopicContext   `json:"context,omitempty"`
	Mahjong *MahjongPracticeStats `json:"mahjong_stats,omitempty"`
}

func topicDigest(value any) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return fmt.Sprintf("%x", sum[:16])
}

func (record *gameTopicRecord) UnmarshalJSON(raw []byte) error {
	type snapshot gameTopicRecord
	if err := json.Unmarshal(raw, (*snapshot)(record)); err != nil || record.Topic == nil {
		return err
	}
	for index, section := range record.Topic.Sections {
		if section.ID == "" {
			record.Topic.Sections[index].ID = "legacy-" + topicDigest([]string{section.Kind, section.Title, section.Markdown})
		}
	}
	for index, drill := range record.Topic.Drills {
		if drill.ID == "" {
			record.Topic.Drills[index].ID = "legacy-" + topicDigest(drill)
		}
	}
	return nil
}

type GameTopicStore struct {
	file *local.File[gameTopicRecord]
}

func NewGameTopicStore(dataDir string) *GameTopicStore {
	return &GameTopicStore{local.New[gameTopicRecord](dataDir, topicSnapshotName)}
}

func (t GameTopic) summary() GameTopicSummary {
	summary := GameTopicSummary{
		AppID: t.AppID, GameName: t.GameName, Subtitle: t.Subtitle, UpdatedAt: t.UpdatedAt,
		LastReadAt: t.LastReadAt, Pinned: t.Pinned,
		Sections: len(t.Sections), Tables: len(t.Tables), Drills: len(t.Drills), Modules: len(t.Modules),
	}
	for _, section := range t.Sections {
		if section.ID == t.LastSectionID {
			summary.LastSectionTitle = section.Title
			break
		}
	}
	return summary
}

func (s *GameTopicStore) List() ([]GameTopicSummary, error) {
	out := []GameTopicSummary{}
	err := s.file.View(func(entries map[string]gameTopicRecord) {
		for _, entry := range entries {
			if entry.Topic != nil {
				out = append(out, entry.Topic.summary())
			}
		}
	})
	slices.SortFunc(out, func(a, b GameTopicSummary) int {
		if a.Pinned != b.Pinned {
			if a.Pinned {
				return -1
			}
			return 1
		}
		if order := b.LastReadAt.Compare(a.LastReadAt); order != 0 {
			return order
		}
		if order := b.UpdatedAt.Compare(a.UpdatedAt); order != 0 {
			return order
		}
		return cmp.Compare(a.AppID, b.AppID)
	})
	return out, err
}

const errTopicChanged topicInputError = "topic item changed"

func (s *GameTopicStore) recordRead(appID uint32, sectionID string, at time.Time) (string, error) {
	key := appIDText(appID)
	err := s.file.Update(func(entries map[string]gameTopicRecord) (bool, error) {
		prior := entries[key].Topic
		if prior == nil {
			if sectionID != "" {
				return false, errTopicChanged
			}
			return false, nil
		}
		topic := *prior
		if sectionID == "" && len(topic.Sections) > 0 {
			sectionID = topic.Sections[max(0, topic.sectionIndex(topic.LastSectionID))].ID
		} else if sectionID != "" && topic.sectionIndex(sectionID) < 0 {
			return false, errTopicChanged
		}
		topic.LastSectionID, topic.LastReadAt = sectionID, at.UTC()
		entries[key] = gameTopicRecord{Topic: &topic}
		return true, nil
	})
	return sectionID, err
}

func (topic GameTopic) sectionIndex(id string) int {
	return slices.IndexFunc(topic.Sections, func(section TopicSection) bool { return section.ID == id })
}

func (s *GameTopicStore) setPinned(appID uint32, pinned bool) error {
	key := appIDText(appID)
	return s.file.Update(func(entries map[string]gameTopicRecord) (bool, error) {
		prior := entries[key].Topic
		if prior == nil {
			return false, topicInputError("game topic does not exist")
		}
		topic := *prior
		topic.Pinned = pinned
		entries[key] = gameTopicRecord{Topic: &topic}
		return true, nil
	})
}

func (t GameTopic) clone() GameTopic {
	t.Tags = slices.Clone(t.Tags)
	t.Modules = slices.Clone(t.Modules)
	t.Sections = slices.Clone(t.Sections)
	t.Sources = slices.Clone(t.Sources)
	t.DrillStats = maps.Clone(t.DrillStats)
	t.Drills = slices.Clone(t.Drills)
	for i := range t.Drills {
		t.Drills[i].Choices = slices.Clone(t.Drills[i].Choices)
	}
	t.Tables = slices.Clone(t.Tables)
	for i := range t.Tables {
		table := &t.Tables[i]
		table.Columns = slices.Clone(table.Columns)
		table.Tags = slices.Clone(table.Tags)
		table.Rows = slices.Clone(table.Rows)
		for j := range table.Rows {
			table.Rows[j] = slices.Clone(table.Rows[j])
		}
	}
	return t
}

func (s *GameTopicStore) Get(appID uint32, query string) (*GameTopic, error) {
	if appID == 0 {
		return nil, topicInputError("use a positive AppID")
	}
	if err := checkTopicText("query", query, maxQueryRunes, false); err != nil {
		return nil, err
	}
	var out *GameTopic
	err := s.file.View(func(entries map[string]gameTopicRecord) {
		if topic := entries[appIDText(appID)].Topic; topic != nil {
			out = new(topic.clone())
		}
	})
	if query = strings.ToLower(strings.TrimSpace(query)); out != nil && query != "" {
		out.filter(query)
	}
	return out, err
}

// A matching table heading, column or tag keeps every row. A cell match
// returns only the matching rows so large reference tables stay searchable.
func (t *GameTopic) filter(query string) {
	matches := func(value string) bool { return strings.Contains(strings.ToLower(value), query) }
	t.Sections = slices.DeleteFunc(t.Sections, func(section TopicSection) bool {
		return !matches(section.Title) && !matches(section.Markdown) && !matches(section.ID) && !matches(section.Kind)
	})
	tables := t.Tables[:0]
	for _, table := range t.Tables {
		if !matches(table.Title) && !matches(table.ID) && !slices.ContainsFunc(table.Tags, matches) &&
			!slices.ContainsFunc(table.Columns, matches) {
			table.Rows = slices.DeleteFunc(table.Rows, func(row []string) bool { return !slices.ContainsFunc(row, matches) })
			if len(table.Rows) == 0 {
				continue
			}
		}
		tables = append(tables, table)
	}
	t.Tables = tables
}

func upsertTopicItems[T any](existing, added []T, id func(T) string) []T {
	if len(added) == 0 {
		return existing
	}
	merged := slices.Clone(existing)
	for _, item := range added {
		key := id(item)
		if i := slices.IndexFunc(merged, func(prior T) bool { return id(prior) == key }); i >= 0 {
			merged[i] = item
		} else {
			merged = append(merged, item)
		}
	}
	return merged
}

func (s *GameTopicStore) Upsert(update GameTopicUpdate, at time.Time) (*GameTopic, error) {
	if update.AppID == 0 {
		return nil, topicInputError("use a positive AppID")
	}
	if err := checkTopicCounts(len(update.Sections), len(update.Tables), len(update.Drills), len(update.Sources)); err != nil {
		return nil, err
	}
	at = at.UTC()
	key := appIDText(update.AppID)
	var out *GameTopic
	err := s.file.Update(func(entries map[string]gameTopicRecord) (bool, error) {
		prior := entries[key].Topic
		if prior == nil {
			count := 0
			for _, entry := range entries {
				if entry.Topic != nil {
					count++
				}
			}
			if count >= maxGameTopics {
				return false, topicInputError(fmt.Sprintf("at most %d game topics can be saved", maxGameTopics))
			}
		}
		topic := GameTopic{AppID: update.AppID}
		if prior != nil && !update.Replace {
			topic = *prior
		}
		topic.UpdatedAt = at
		if update.GameName != nil {
			topic.GameName = *update.GameName
		}
		if update.Subtitle != nil {
			topic.Subtitle = *update.Subtitle
		}
		if update.Tags != nil {
			topic.Tags = update.Tags
		}
		if update.LastSyncedNewsAt != nil {
			topic.LastSyncedNewsAt = *update.LastSyncedNewsAt
		}
		sections := slices.Clone(update.Sections)
		for i := range sections {
			sections[i].UpdatedAt = at
		}
		topic.Sections = upsertTopicItems(topic.Sections, sections, func(item TopicSection) string { return item.ID })
		topic.Tables = upsertTopicItems(topic.Tables, update.Tables, func(item TopicTable) string { return item.ID })
		topic.Drills = upsertTopicItems(topic.Drills, update.Drills, func(item TopicDrill) string { return item.ID })
		topic.Sources = upsertTopicItems(topic.Sources, update.Sources, func(item TopicSource) string { return item.URL })
		topic.Modules = upsertTopicItems(topic.Modules, update.Modules, func(item string) string { return item })
		if prior != nil && update.Replace {
			topic.Pinned, topic.LastReadAt = prior.Pinned, prior.LastReadAt
			if slices.ContainsFunc(topic.Sections, func(section TopicSection) bool { return section.ID == prior.LastSectionID }) {
				topic.LastSectionID = prior.LastSectionID
			}
			topic.DrillStats = make(map[string]DrillProgress)
			for _, drill := range topic.Drills {
				if progress, ok := prior.DrillStats[drill.ID]; ok {
					topic.DrillStats[drill.ID] = progress
				}
			}
		}
		if err := topic.validate(); err != nil {
			return false, err
		}
		entries[key] = gameTopicRecord{Topic: new(topic.clone())}
		out = new(topic.clone())
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Delete removes a topic when kind and id are empty, or removes one item.
func (s *GameTopicStore) Delete(appID uint32, kind, id string, at time.Time) (bool, error) {
	if appID == 0 {
		return false, topicInputError("use a positive AppID")
	}
	switch kind {
	case "":
		if id != "" {
			return false, topicInputError("use section, table or drill with an item ID")
		}
	case "section", "table", "drill":
		if err := checkTopicText("item ID", id, maxTopicIDRunes, true); err != nil {
			return false, err
		}
	default:
		return false, topicInputError("use section, table or drill with an item ID")
	}
	key := appIDText(appID)
	deleted := false
	err := s.file.Update(func(entries map[string]gameTopicRecord) (bool, error) {
		prior := entries[key].Topic
		if prior == nil {
			return false, nil
		}
		if kind == "" {
			delete(entries, key)
			deleted = true
			return true, nil
		}
		topic := prior.clone()
		before := len(topic.Sections) + len(topic.Tables) + len(topic.Drills)
		switch kind {
		case "section":
			topic.Sections = slices.DeleteFunc(topic.Sections, func(item TopicSection) bool { return item.ID == id })
			if topic.LastSectionID == id {
				topic.LastSectionID = ""
			}
		case "table":
			topic.Tables = slices.DeleteFunc(topic.Tables, func(item TopicTable) bool { return item.ID == id })
		case "drill":
			topic.Drills = slices.DeleteFunc(topic.Drills, func(item TopicDrill) bool { return item.ID == id })
			delete(topic.DrillStats, id)
		}
		deleted = before != len(topic.Sections)+len(topic.Tables)+len(topic.Drills)
		if deleted {
			topic.UpdatedAt = at.UTC()
			entries[key] = gameTopicRecord{Topic: &topic}
		}
		return deleted, nil
	})
	return deleted && err == nil, err
}

func (s *GameTopicStore) RecordDrillAttempt(appID uint32, id, revision string, choice int, at time.Time) (bool, error) {
	key := appIDText(appID)
	var correct bool
	err := s.file.Update(func(entries map[string]gameTopicRecord) (bool, error) {
		prior := entries[key].Topic
		if prior == nil {
			return false, errTopicChanged
		}
		index := prior.drillIndex(id)
		if index < 0 || topicDigest(prior.Drills[index]) != revision || choice < 0 || choice >= len(prior.Drills[index].Choices) {
			return false, errTopicChanged
		}
		topic := *prior
		topic.DrillStats = maps.Clone(prior.DrillStats)
		if topic.DrillStats == nil {
			topic.DrillStats = make(map[string]DrillProgress)
		}
		progress := topic.DrillStats[id]
		progress.Attempts++
		correct = choice == topic.Drills[index].AnswerIndex
		if correct {
			progress.Correct++
		}
		progress.LastAttemptAt = at.UTC()
		topic.DrillStats[id] = progress
		entries[key] = gameTopicRecord{Topic: &topic}
		return true, nil
	})
	return correct, err
}

func (topic GameTopic) drillIndex(id string) int {
	return slices.IndexFunc(topic.Drills, func(drill TopicDrill) bool { return drill.ID == id })
}

func (s *GameTopicStore) Context() (*ActiveTopicContext, error) {
	var out *ActiveTopicContext
	err := s.file.View(func(entries map[string]gameTopicRecord) {
		if context := entries[topicContextKey].Context; context != nil {
			out = new(*context)
		}
	})
	return out, err
}

func (s *GameTopicStore) SetContext(context ActiveTopicContext, at time.Time) error {
	switch context.Kind {
	case "topic_build", "topic_refresh":
		if context.AppID == 0 {
			return topicInputError("topic build and refresh need a positive AppID")
		}
	case "mahjong_review":
		if _, count, err := parseMahjongTiles(context.HandCode); err != nil || count != mahjongHandSize {
			return topicInputError("Mahjong review needs a valid 14-tile MPSZ hand")
		}
	default:
		return topicInputError("use topic_build, topic_refresh or mahjong_review as the context kind")
	}
	for _, field := range []struct {
		name, value string
		limit       int
	}{
		{"game name", context.GameName, maxTopicTitleRunes},
		{"hand code", context.HandCode, 128},
		{"analysis summary", context.AnalysisSummary, 2_000},
		{"notes", context.Notes, 1_000},
	} {
		if err := checkTopicText(field.name, field.value, field.limit, false); err != nil {
			return err
		}
	}
	context.UpdatedAt = at.UTC()
	return s.file.Update(func(entries map[string]gameTopicRecord) (bool, error) {
		entries[topicContextKey] = gameTopicRecord{Context: &context}
		return true, nil
	})
}

func (s *GameTopicStore) MahjongStats() (MahjongPracticeStats, error) {
	var out MahjongPracticeStats
	err := s.file.View(func(entries map[string]gameTopicRecord) {
		if prior := entries[mahjongStatsKey].Mahjong; prior != nil {
			out = *prior
			out.RecentMissedHands = slices.Clone(prior.RecentMissedHands)
		}
	})
	return out, err
}

func (s *GameTopicStore) RecordMahjongAttempt(analysis MahjongAnalysis, discard MahjongTile) (MahjongPracticeStats, error) {
	i := slices.IndexFunc(analysis.Discards, func(option MahjongDiscard) bool { return option.Discard == discard })
	if i < 0 {
		return MahjongPracticeStats{}, topicInputError("select a discard from the analyzed hand")
	}
	var out MahjongPracticeStats
	err := s.file.Update(func(entries map[string]gameTopicRecord) (bool, error) {
		var stats MahjongPracticeStats
		if prior := entries[mahjongStatsKey].Mahjong; prior != nil {
			stats = *prior
		}
		stats.TotalAttempts++
		if analysis.Discards[i].Best {
			stats.OptimalHits++
			stats.CurrentStreak++
			stats.BestStreak = max(stats.BestStreak, stats.CurrentStreak)
		} else {
			stats.CurrentStreak = 0
			stats.RecentMissedHands = append([]string{analysis.Hand}, stats.RecentMissedHands[:min(len(stats.RecentMissedHands), maxMahjongMisses-1)]...)
		}
		entries[mahjongStatsKey] = gameTopicRecord{Mahjong: &stats}
		out = stats
		out.RecentMissedHands = slices.Clone(stats.RecentMissedHands)
		return true, nil
	})
	return out, err
}

type topicInputError string

func (e topicInputError) Error() string { return string(e) }

func checkTopicText(field, value string, limit int, required bool) error {
	if required && strings.TrimSpace(value) == "" {
		return topicInputError(field + " is required")
	}
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) > limit {
		return topicInputError(fmt.Sprintf("%s must use valid UTF-8 and at most %d characters", field, limit))
	}
	return nil
}

func checkTopicLabels(field string, values []string, limit, runes int) error {
	if len(values) > limit {
		return topicInputError(fmt.Sprintf("at most %d %s are allowed", limit, field))
	}
	for _, value := range values {
		if err := checkTopicText(field, value, runes, true); err != nil {
			return err
		}
	}
	return nil
}

func checkTopicCounts(sections, tables, drills, sources int) error {
	if sections > maxTopicSections || tables > maxTopicTables || drills > maxTopicDrills || sources > maxTopicSources {
		return topicInputError(fmt.Sprintf("a topic allows up to %d sections, %d tables, %d drills and %d sources",
			maxTopicSections, maxTopicTables, maxTopicDrills, maxTopicSources))
	}
	return nil
}

func checkTopicItem(id, title string) error {
	if err := checkTopicText("item ID", id, maxTopicIDRunes, true); err != nil {
		return err
	}
	return checkTopicText("item title", title, maxTopicTitleRunes, true)
}

func (t GameTopic) validate() error {
	if err := checkTopicText("game name", t.GameName, maxTopicTitleRunes, true); err != nil {
		return err
	}
	if err := checkTopicText("subtitle", t.Subtitle, 240, false); err != nil {
		return err
	}
	if t.LastSyncedNewsAt < 0 {
		return topicInputError("last_synced_news_at must be Unix seconds or zero")
	}
	if err := checkTopicLabels("tags", t.Tags, maxTopicTags, maxTopicIDRunes); err != nil {
		return err
	}
	if err := checkTopicLabels("modules", t.Modules, maxTopicModules, maxTopicIDRunes); err != nil {
		return err
	}
	if err := checkTopicCounts(len(t.Sections), len(t.Tables), len(t.Drills), len(t.Sources)); err != nil {
		return err
	}
	for _, section := range t.Sections {
		if err := checkTopicItem(section.ID, section.Title); err != nil {
			return err
		}
		switch section.Kind {
		case "overview", "builds", "tips", "achievements", "custom":
		default:
			return topicInputError("section kind must be overview, builds, tips, achievements or custom")
		}
		if err := checkTopicText("section Markdown", section.Markdown, maxTopicMarkdownRunes, true); err != nil {
			return err
		}
	}
	for _, table := range t.Tables {
		if err := table.validate(); err != nil {
			return err
		}
	}
	for _, drill := range t.Drills {
		if err := drill.validate(); err != nil {
			return err
		}
	}
	for _, source := range t.Sources {
		if err := source.validate(); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	if len(raw) > maxGameTopicBytes {
		return topicInputError(fmt.Sprintf("a game topic may use up to %d KiB of JSON", maxGameTopicBytes>>10))
	}
	return nil
}

func (t TopicTable) validate() error {
	if err := checkTopicItem(t.ID, t.Title); err != nil {
		return err
	}
	if len(t.Columns) == 0 || len(t.Rows) > maxTopicRows {
		return topicInputError(fmt.Sprintf("tables need columns and allow up to %d rows", maxTopicRows))
	}
	if err := checkTopicLabels("columns", t.Columns, maxTopicColumns, maxTopicIDRunes); err != nil {
		return err
	}
	if err := checkTopicLabels("table tags", t.Tags, maxTopicTags, maxTopicIDRunes); err != nil {
		return err
	}
	for _, row := range t.Rows {
		if len(row) != len(t.Columns) {
			return topicInputError("each table row must match the number of columns")
		}
		for _, cell := range row {
			if err := checkTopicText("table cell", cell, 512, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d TopicDrill) validate() error {
	if err := checkTopicItem(d.ID, d.Title); err != nil {
		return err
	}
	if len(d.Choices) < 2 || d.AnswerIndex < 0 || d.AnswerIndex >= len(d.Choices) {
		return topicInputError("drills need at least two choices and a valid zero-based answer index")
	}
	if err := checkTopicLabels("choices", d.Choices, maxTopicChoices, 320); err != nil {
		return err
	}
	if err := checkTopicText("drill prompt", d.Prompt, 2_000, true); err != nil {
		return err
	}
	if err := checkTopicText("drill explanation", d.Explanation, 2_000, false); err != nil {
		return err
	}
	return checkTopicText("drill difficulty", d.Difficulty, maxTopicIDRunes, false)
}

func (s TopicSource) validate() error {
	if err := checkTopicText("source title", s.Title, maxTopicTitleRunes, true); err != nil {
		return err
	}
	if err := checkTopicText("source URL", s.URL, 2_048, true); err != nil {
		return err
	}
	u, err := url.Parse(s.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return topicInputError("sources need an absolute HTTPS URL")
	}
	return checkTopicText("source note", s.Note, 512, false)
}
