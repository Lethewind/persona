package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
)

func exampleTopicUpdate(appID uint32) GameTopicUpdate {
	return GameTopicUpdate{
		AppID: appID, GameName: new("Mahjong Soul"), Subtitle: new("Riichi guide"),
		Tags: []string{"mahjong"}, Modules: []string{"mahjong_trainer"},
		Sections: []TopicSection{
			{ID: "waits", Title: "Waits", Kind: "overview", Markdown: "Compare a ryanmen and a kanchan."},
			{ID: "rules", Title: "Rules", Kind: "tips", Markdown: "Hands need a yaku."},
		},
		Tables: []TopicTable{{
			ID: "wait-types", Title: "Wait types", Tags: []string{"efficiency"}, Columns: []string{"Shape", "Description"},
			Rows: [][]string{{"Ryanmen", "Two-sided"}, {"Kanchan", "Closed wait"}},
		}},
		Drills:  []TopicDrill{{ID: "wait-test", Title: "Choose", Prompt: "Which shape has more waits?", Choices: []string{"Ryanmen", "Kanchan"}, AnswerIndex: 0}},
		Sources: []TopicSource{{Title: "Rules", URL: "https://www.worldriichi.org/wrc-rules"}},
	}
}

func TestGameTopicReadsLegacySnapshot(t *testing.T) {
	dir := t.TempDir()
	store := NewGameTopicStore(dir)
	requireStoreOK(t, os.Mkdir(filepath.Join(dir, storeDirectory), 0o700))
	path := filepath.Join(dir, storeDirectory, "game-topics.json")
	legacy := `{"version":1,"entries":{"42":{"topic":{"appid":42,"game_name":"Legacy guide","updated_at":"2026-01-15T10:00:00Z"}}}}`
	requireStoreOK(t, os.WriteFile(path, []byte(legacy), 0o600))
	topic, err := store.Get(42, "")
	requireStoreOK(t, err)
	if topic == nil || topic.GameName != "Legacy guide" || topic.Pinned || !topic.LastReadAt.IsZero() || topic.LastSectionID != "" {
		t.Fatalf("unexpected legacy guide: %+v", topic)
	}
	_, err = store.Upsert(GameTopicUpdate{AppID: 42, Subtitle: new("Updated")}, fixtureObservationAt)
	requireStoreOK(t, err)
	raw, err := os.ReadFile(path)
	requireStoreOK(t, err)
	assertHidden(t, string(raw), "last_section_id", "last_read_at", "pinned")
}

func TestLegacyTopicSnapshotPreservesReaderAndReservedRecords(t *testing.T) {
	dir := t.TempDir()
	requireStoreOK(t, os.Mkdir(filepath.Join(dir, storeDirectory), 0o700))
	path := filepath.Join(dir, storeDirectory, "game-topics.json")
	legacy := `{"version":1,"entries":{
		"42":{"topic":{"appid":42,"game_name":"Legacy","updated_at":"2026-01-01T00:00:00Z",
			"pinned":true,"last_read_at":"2026-01-02T00:00:00Z","last_section_id":"rules",
			"sections":[{"id":"rules","title":"Rules","kind":"tips","markdown":"Keep this"}],
			"tables":[{"id":"items","title":"Items","columns":["Name"],"rows":[["Shield"]]}],
			"drills":[{"id":"quiz","title":"Quiz","prompt":"Pick","choices":["A","B"],"answer_index":1}],
			"drill_stats":{"quiz":{"attempts":3,"correct":2}}}},
		"active":{"context":{"kind":"topic_refresh","appid":42,"notes":"Targeted update"}},
		"mahjong":{"mahjong_stats":{"total_attempts":7,"recent_missed_hands":["123m"]}}
	}}`
	requireStoreOK(t, os.WriteFile(path, []byte(legacy), 0o600))
	store := NewGameTopicStore(dir)
	before, err := store.Get(42, "")
	requireStoreOK(t, err)
	list, err := store.List()
	requireStoreOK(t, err)
	if len(list) != 1 || !list[0].Pinned || list[0].LastSectionTitle != "Rules" || list[0].LastReadAt.IsZero() ||
		list[0].Tables != 1 || list[0].Drills != 1 || before.DrillStats["quiz"].Correct != 2 {
		t.Fatalf("legacy reader snapshot: %+v, %+v", list, before)
	}
	raw, err := os.ReadFile(path)
	requireStoreOK(t, err)
	if string(raw) != legacy {
		t.Fatal("reading a legacy snapshot rewrote it")
	}
	_, err = store.Upsert(GameTopicUpdate{AppID: 42, Subtitle: new("Revised")}, fixtureObservationAt)
	requireStoreOK(t, err)
	store = NewGameTopicStore(dir)
	after, err := store.Get(42, "")
	requireStoreOK(t, err)
	before.Subtitle, before.UpdatedAt = "Revised", fixtureObservationAt.UTC()
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("merge changed unrelated fields: %+v", after)
	}
	active, err := store.Context()
	requireStoreOK(t, err)
	stats, err := store.MahjongStats()
	requireStoreOK(t, err)
	if active == nil || active.AppID != 42 || active.Notes != "Targeted update" || stats.TotalAttempts != 7 ||
		!reflect.DeepEqual(stats.RecentMissedHands, []string{"123m"}) {
		t.Fatalf("reserved records after reopen: %+v, %+v", active, stats)
	}
}

func TestGameTopicStoreCRUDAndSearch(t *testing.T) {
	dir := t.TempDir()
	store := NewGameTopicStore(dir)
	at := fixtureObservationAt
	const appID = 1329410
	created, err := store.Upsert(exampleTopicUpdate(appID), at)
	requireStoreOK(t, err)
	if created.AppID != appID || created.GameName != "Mahjong Soul" || !created.Sections[0].UpdatedAt.Equal(at) {
		t.Fatalf("created topic: %+v", created)
	}
	correct, err := store.RecordDrillAttempt(appID, "wait-test", topicDigest(created.Drills[0]), 1, at)
	requireStoreOK(t, err)
	if correct {
		t.Fatal("wrong choice graded as correct")
	}
	progress := DrillProgress{Attempts: 1, LastAttemptAt: at.UTC()}

	later := at.Add(time.Hour)
	updated, err := store.Upsert(GameTopicUpdate{
		AppID: appID, LastSyncedNewsAt: new(later.Unix()), Modules: []string{"mahjong_trainer", "wiki"},
		Sections: []TopicSection{{ID: "waits", Title: "Waits", Kind: "overview", Markdown: "RYANMEN has two sides."}},
		Tables: []TopicTable{
			{ID: "wait-types", Title: "Wait types", Columns: []string{"Shape"}, Rows: [][]string{{"Ryanmen"}, {"Kanchan"}}},
			{ID: "scoring", Title: "Scoring", Columns: []string{"Yaku"}, Rows: [][]string{{"Riichi"}}},
		},
		Drills:  []TopicDrill{{ID: "wait-test", Title: "Choose", Prompt: "Which shape is two-sided?", Choices: []string{"Ryanmen", "Kanchan"}}},
		Sources: []TopicSource{{Title: "WRC Rules", URL: "https://www.worldriichi.org/wrc-rules", Note: "Official tournament rules"}},
	}, later)
	requireStoreOK(t, err)
	if updated.GameName != created.GameName || !updated.UpdatedAt.Equal(later) || !updated.Sections[0].UpdatedAt.Equal(later) ||
		!updated.Sections[1].UpdatedAt.Equal(at) || updated.LastSyncedNewsAt != later.Unix() ||
		len(updated.Modules) != 2 || len(updated.Sources) != 1 || updated.Sources[0].Title != "WRC Rules" ||
		len(updated.Drills) != 1 || updated.DrillStats["wait-test"] != progress {
		t.Fatalf("merged topic: %+v", updated)
	}

	store = NewGameTopicStore(dir)
	matches, err := store.Get(appID, " Ryanmen ")
	requireStoreOK(t, err)
	if len(matches.Sections) != 1 || matches.Sections[0].ID != "waits" ||
		len(matches.Tables) != 1 || len(matches.Tables[0].Rows) != 1 || matches.Tables[0].Rows[0][0] != "Ryanmen" {
		t.Fatalf("search matches: %+v", matches)
	}
	matches, err = store.Get(appID, "wait types")
	requireStoreOK(t, err)
	if len(matches.Tables) != 1 || len(matches.Tables[0].Rows) != 2 {
		t.Fatalf("search by table title: %+v", matches)
	}
	summaries, err := store.List()
	requireStoreOK(t, err)
	if len(summaries) != 1 || summaries[0].Sections != 2 || summaries[0].Tables != 2 ||
		summaries[0].Drills != 1 || summaries[0].Modules != 2 || !summaries[0].UpdatedAt.Equal(later) {
		t.Fatalf("topic summaries: %+v", summaries)
	}

	for _, selector := range [][2]string{{"section", "rules"}, {"table", "scoring"}, {"drill", "wait-test"}} {
		deleted, err := store.Delete(appID, selector[0], selector[1], later)
		requireStoreOK(t, err)
		if !deleted {
			t.Fatalf("did not delete %v", selector)
		}
	}
	topic, err := store.Get(appID, "")
	requireStoreOK(t, err)
	if len(topic.Sections) != 1 || len(topic.Tables) != 1 || len(topic.Drills) != 0 || len(topic.DrillStats) != 0 {
		t.Fatalf("partial deletions: %+v", topic)
	}
	replacement, err := store.Upsert(GameTopicUpdate{AppID: appID, Replace: true, GameName: new("New title")}, at)
	requireStoreOK(t, err)
	if replacement.GameName != "New title" || replacement.Subtitle != "" || len(replacement.Sections) != 0 ||
		len(replacement.Tables) != 0 || len(replacement.Sources) != 0 || len(replacement.Modules) != 0 || replacement.LastSyncedNewsAt != 0 {
		t.Fatalf("full replacement: %+v", replacement)
	}
	deleted, err := store.Delete(appID, "", "", later)
	requireStoreOK(t, err)
	topic, err = store.Get(appID, "")
	requireStoreOK(t, err)
	if !deleted || topic != nil {
		t.Fatalf("deleted topic still present: %+v", topic)
	}
}

func TestGameTopicStoreRejectsOversizeOrInvalidWrites(t *testing.T) {
	store := NewGameTopicStore("")
	at := fixtureObservationAt
	const appID = 12
	original, err := store.Upsert(exampleTopicUpdate(appID), at)
	requireStoreOK(t, err)
	for _, tt := range []struct {
		name   string
		change func(*GameTopicUpdate)
	}{
		{"markdown", func(p *GameTopicUpdate) { p.Sections[0].Markdown = strings.Repeat("牌", maxTopicMarkdownRunes+1) }},
		{"total size", func(p *GameTopicUpdate) {
			p.Sections = nil
			for i := range 5 {
				p.Sections = append(p.Sections, TopicSection{
					ID: fmt.Sprint(i), Title: "Long section", Kind: "overview", Markdown: strings.Repeat("牌", maxTopicMarkdownRunes),
				})
			}
		}},
		{"section kind", func(p *GameTopicUpdate) { p.Sections[0].Kind = "unknown" }},
		{"table rows", func(p *GameTopicUpdate) { p.Tables[0].Rows = make([][]string, maxTopicRows+1) }},
		{"wrong columns", func(p *GameTopicUpdate) { p.Tables[0].Rows[0] = []string{"Ryanmen"} }},
		{"answer index", func(p *GameTopicUpdate) { p.Drills[0].AnswerIndex = 2 }},
		{"non-HTTPS link", func(p *GameTopicUpdate) { p.Sources[0].URL = "http://example.com" }},
		{"missing URL host", func(p *GameTopicUpdate) { p.Sources[0].URL = "https:///guide" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			update := exampleTopicUpdate(appID)
			update.Sections[0].Title = "Must not persist"
			tt.change(&update)
			if _, err := store.Upsert(update, at.Add(time.Hour)); err == nil {
				t.Fatal("accepted invalid update")
			}
			current, err := store.Get(appID, "")
			requireStoreOK(t, err)
			if !reflect.DeepEqual(current, original) {
				t.Fatalf("failed update modified saved topic: %+v", current)
			}
		})
	}
	for id := uint32(100); id < 100+maxGameTopics-1; id++ {
		_, err := store.Upsert(GameTopicUpdate{AppID: id, GameName: new("Game")}, at)
		requireStoreOK(t, err)
	}
	if _, err := store.Upsert(GameTopicUpdate{AppID: 999, GameName: new("Extra")}, at); err == nil {
		t.Fatal("accepted a topic beyond the topic limit")
	}
	original.Tables[0].Rows[0][0] = "Modified on return"
	current, err := store.Get(appID, "")
	requireStoreOK(t, err)
	if current.Tables[0].Rows[0][0] != "Ryanmen" {
		t.Fatalf("mutating a table read changed the store: %+v", current)
	}
}

func TestGameTopicStoreConcurrentUpserts(t *testing.T) {
	dir := t.TempDir()
	at := fixtureObservationAt
	const appID = 1329410
	_, err := NewGameTopicStore(dir).Upsert(GameTopicUpdate{AppID: appID, GameName: new("Mahjong Soul")}, at)
	requireStoreOK(t, err)
	var writers sync.WaitGroup
	for i := range 12 {
		writers.Go(func() {
			_, err := NewGameTopicStore(dir).Upsert(GameTopicUpdate{
				AppID: appID, Sections: []TopicSection{{ID: fmt.Sprint(i), Title: "Tips", Kind: "tips", Markdown: "Count your waits."}},
			}, at)
			if err != nil {
				t.Error(err)
			}
		})
	}
	writers.Wait()
	topic, err := NewGameTopicStore(dir).Get(appID, "")
	requireStoreOK(t, err)
	if len(topic.Sections) != 12 {
		t.Fatalf("concurrent upserts lost sections: %+v", topic.Sections)
	}
}

func TestGameTopicsAreEssentialAcrossLRUAndClear(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PERSONA_EXTENSION_DATA_DIR", dir)
	at := fixtureObservationAt
	a := &app{}
	exttest.Start(t, manifest, serveSteam(t, a, nil, func() time.Time { return at }))
	s := a.stores.topics
	const appID = 1329410
	_, err := s.Upsert(exampleTopicUpdate(appID), at)
	requireStoreOK(t, err)
	requireStoreOK(t, s.SetContext(ActiveTopicContext{Kind: "topic_build", AppID: appID}, at))

	drill, err := AnalyzeMahjongHand("456m24p45s1122233z", "")
	requireStoreOK(t, err)
	active := ActiveTopicContext{Kind: "mahjong_review", AppID: appID, GameName: "Mahjong Soul", HandCode: drill.Hand, Notes: "Review the waits"}
	requireStoreOK(t, s.SetContext(active, at))
	active.UpdatedAt = at
	for range 2 {
		_, err := s.RecordMahjongAttempt(drill, drill.Discards[0].Discard)
		requireStoreOK(t, err)
	}
	for range maxMahjongMisses + 3 {
		_, err := s.RecordMahjongAttempt(drill, drill.Discards[len(drill.Discards)-1].Discard)
		requireStoreOK(t, err)
	}
	_, err = s.RecordMahjongAttempt(drill, drill.Discards[0].Discard)
	requireStoreOK(t, err)

	path := filepath.Join(dir, storeDirectory, "game-topics.json")
	before, err := os.ReadFile(path)
	requireStoreOK(t, err)
	disk := a.cache.disk
	disk.Limit = 64
	disk.Write("profile.json", disk.Generation(), make([]byte, 48))
	disk.Write("library.json", disk.Generation(), make([]byte, 48))
	stats := a.storageBreakdown()
	if stats.Essential["topics"] != (storagePart{Bytes: int64(len(before)), Files: 1, Items: 3}) ||
		stats.EssentialBytes != int64(len(before)) || stats.CacheBytes != 48 {
		t.Fatalf("storage after LRU eviction: %+v", stats)
	}
	requireStoreOK(t, a.clearCache())
	after, err := os.ReadFile(path)
	requireStoreOK(t, err)
	if !bytes.Equal(before, after) || a.storageBreakdown().CacheBytes != 0 {
		t.Fatal("clear cache modified essential data or left cached bytes")
	}
	reopened := NewGameTopicStore(dir)
	got, err := reopened.Context()
	requireStoreOK(t, err)
	if got == nil || *got != active {
		t.Fatalf("active context after reopening: %+v", got)
	}
	practice, err := reopened.MahjongStats()
	requireStoreOK(t, err)
	if practice.TotalAttempts != maxMahjongMisses+6 || practice.OptimalHits != 3 || practice.CurrentStreak != 1 ||
		practice.BestStreak != 2 || len(practice.RecentMissedHands) != maxMahjongMisses || practice.RecentMissedHands[0] != drill.Hand {
		t.Fatalf("reopened practice stats: %+v", practice)
	}
}
