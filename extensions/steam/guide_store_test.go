package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/guide"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/local"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

func guideFixture() guide.Guide {
	return guide.Guide{AppID: 42, GameName: "Voyage", Revision: 1,
		Content: guide.Content{
			Stages: []guide.Stage{{ID: "first", Title: "Arrival"}, {ID: "last", Title: "Hidden island"}},
			Chapters: []guide.Chapter{
				{ID: "start", Title: "Start", Body: "Open the map", Stage: "first"},
				{ID: "hidden_chapter", Title: "Hidden ending", Body: "Spoilers", Stage: "last"},
			},
			Entries: []guide.Entry{
				{ID: "wind", Kind: guide.Mechanic, Title: "Wind", Aliases: []string{"Breeze"}, Stage: "first", Body: "Sail east", RelatedIDs: []string{"boat", "hidden_boss"}, Revision: 1},
				{ID: "hidden_boss", Kind: guide.Boss, Title: "Hidden Kraken", Stage: "last", Body: "Run", Revision: 1},
			},
			Builds: []guide.Build{{ID: "boat", Name: "Raft", Stage: "first", Idea: "Float", Alternatives: []string{"Canoe"}, EntryIDs: []string{"wind", "hidden_boss"}}},
			Tables: []guide.ReferenceTable{{ID: "map", Stage: "first", Title: "Map", Columns: []string{"Where"}, Rows: []guide.ReferenceRow{{ID: "island", Cells: []string{"Hidden island"}, EntryRef: "hidden_boss"}}}},
		},
		ReaderState:   guide.ReaderState{CurrentStage: "first", SpoilerPolicy: guide.CurrentStageOnly, LastChapterID: "start", Pinned: true},
		PersonalNotes: []guide.PersonalNote{{ID: "mine", Body: "Private journal", ChapterID: "start"}},
	}
}

func createGuideFixture(t *testing.T, store *GuideStore, scope workspace.Scope) workspace.ObjectRef {
	t.Helper()
	target, err := guideRef(scope, 42)
	if err != nil {
		t.Fatal(err)
	}
	if _, committed, err := store.Create(scope, target, "create", guideFixture()); err != nil || !committed {
		t.Fatalf("create: %v, %v", committed, err)
	}
	return target
}

func TestGuideMigrationNonDestructive(t *testing.T) {
	dir := t.TempDir()
	old := NewGameTopicStore(dir)
	legacy := exampleTopicUpdate(42)
	legacy.Sections[0].ID = "第一节 / intro"
	legacy.Tables[0].Rows = append(legacy.Tables[0].Rows, slices.Clone(legacy.Tables[0].Rows[0]))
	legacy.LastSyncedNewsAt = new(int64(123))
	now := time.Unix(150, 0).UTC()
	_, err := old.Upsert(legacy, now)
	requireStoreOK(t, err)
	requireStoreOK(t, old.setPinned(42, true))
	_, err = old.recordRead(42, legacy.Sections[0].ID, now)
	requireStoreOK(t, err)
	_, err = old.RecordDrillAttempt(42, "wait-test", topicDigest(legacy.Drills[0]), 0, now)
	requireStoreOK(t, err)
	requireStoreOK(t, old.SetContext(ActiveTopicContext{Kind: "topic_refresh", AppID: 42, Notes: "not-for-import"}, now))
	topic, err := old.Get(42, "")
	requireStoreOK(t, err)
	path := filepath.Join(dir, local.Directory, "game-topics.json")
	before, err := os.ReadFile(path)
	requireStoreOK(t, err)
	owner, _ := workspace.AccountScope("76561197960265729")
	ref, converted, err := ConvertLegacyTopic(*topic, owner)
	requireStoreOK(t, err)
	if _, _, err := ConvertLegacyTopic(*topic, workspace.Scope{}); err == nil {
		t.Fatal("inferred a legacy account")
	}
	store := NewGuideStore(dir)
	for attempt := range 2 {
		committed, err := store.ImportLegacy(*topic, owner)
		if err != nil || committed != (attempt == 0) {
			t.Fatalf("import %d: %v, %v", attempt, committed, err)
		}
		store = NewGuideStore(dir)
	}
	book, revision, err := store.Read(owner, ref)
	requireStoreOK(t, err)
	if revision != 1 || !reflect.DeepEqual(book, converted) || book.Chapters[0].ID != topic.LastSectionID || book.ReaderState.LastChapterID != topic.LastSectionID ||
		!book.ReaderState.Pinned || !book.ReaderState.LastReadAt.Equal(now) || book.Sources[0].URL != topic.Sources[0].URL || book.DrillStats["wait-test"].Correct != 1 ||
		book.NewsCheckedAt.Unix() != 123 || len(book.PatchReviews) > 0 || !slices.Equal(book.Modules, topic.Modules) {
		t.Fatalf("lossy migration: %+v", book)
	}
	rows := book.Tables[0].Rows
	edit := workspace.Edit[guide.Patch]{ExpectedRevision: 1, RequestID: "update", Operation: guide.Patch{Rows: []guide.RowPatch{{
		TableID: book.Tables[0].ID, Row: guide.ReferenceRow{ID: rows[0].ID, Cells: []string{"Edited", "Keep this"}},
	}}}}
	_, _, err = store.Apply(owner, ref, edit)
	requireStoreOK(t, err)
	if committed, err := store.ImportLegacy(*topic, owner); err != nil || committed {
		t.Fatalf("reimport after revision: %v, %v", committed, err)
	}
	if current, _, err := store.Read(owner, ref); err != nil || current.Tables[0].Rows[0].Cells[0] != "Edited" {
		t.Fatalf("reimport overwrote revised row: %v", err)
	}
	topic.Tables[0].Rows[0], topic.Tables[0].Rows[1] = topic.Tables[0].Rows[1], topic.Tables[0].Rows[0]
	topic.LastSectionID = "removed"
	_, reordered, err := ConvertLegacyTopic(*topic, owner)
	if err != nil || reordered.ReaderState.LastChapterID != "" || rows[0].ID == "" || rows[0].ID == rows[2].ID || reordered.Tables[0].Rows[1].ID != rows[0].ID {
		t.Fatalf("invalid position or unstable row ID: %v", err)
	}
	after, err := os.ReadFile(path)
	requireStoreOK(t, err)
	raw, err := os.ReadFile(filepath.Join(dir, local.Directory, "guides-v2.json"))
	requireStoreOK(t, err)
	if !bytes.Equal(before, after) || bytes.Contains(raw, []byte("not-for-import")) || bytes.Contains(raw, []byte("76561197960265729")) {
		t.Fatal("modified legacy store or leaked reserved data")
	}
}

func TestGuideMigrationDuplicateIDsAndSourceCredentials(t *testing.T) {
	legacy := exampleTopicUpdate(42)
	section := legacy.Sections[0]
	reserved := legacy.Sections[1]
	reserved.ID = section.ID + "-2"
	unnamed := section
	unnamed.ID = ""
	source := TopicSource{Title: "Rules", URL: "https://user:secret@example.org/rules?q=1#start"}
	topic := GameTopic{
		AppID: 42, GameName: "Voyage", LastSectionID: reserved.ID,
		Sections: []TopicSection{section, section, reserved, unnamed, unnamed},
		Tables:   []TopicTable{legacy.Tables[0], legacy.Tables[0]},
		Drills:   []TopicDrill{legacy.Drills[0], legacy.Drills[0]},
		Sources:  []TopicSource{source, source, {Title: "Mirror", URL: "https://example.org/rules?q=1#start"}},
	}
	before := topic.clone()
	owner := workspace.PublicScope()
	ref, book, err := ConvertLegacyTopic(topic, owner)
	requireStoreOK(t, err)
	if len(book.Chapters) != 5 || book.Chapters[0].ID != section.ID || book.Chapters[1].ID != "waits-3" || book.Chapters[2].ID != reserved.ID ||
		book.ReaderState.LastChapterID != reserved.ID || book.Chapters[4].ID != book.Chapters[3].ID+"-2" ||
		len(book.Tables) != 2 || book.Tables[1].ID != "wait-types-2" || len(book.Drills) != 2 || book.Drills[1].ID != "wait-test-2" || len(book.Sources) != 3 {
		t.Fatalf("lost content or changed a reserved ID: %+v", book)
	}
	for _, item := range book.Sources {
		if item.URL != "https://example.org/rules?q=1#start" {
			t.Fatalf("unexpected migrated source: %q", item.URL)
		}
	}
	dir := t.TempDir()
	for attempt := range 2 {
		store := NewGuideStore(dir)
		committed, err := store.ImportLegacy(topic, owner)
		if err != nil || committed != (attempt == 0) {
			t.Fatalf("import %d: committed=%v, err=%v", attempt, committed, err)
		}
		saved, _, err := store.Read(owner, ref)
		requireStoreOK(t, err)
		if !reflect.DeepEqual(saved, book) || !reflect.DeepEqual(topic, before) {
			t.Fatal("migration was unstable or changed the original topic")
		}
	}
}

func TestGuideStoreScopeRollbackAndReplay(t *testing.T) {
	for _, dir := range []string{"", t.TempDir()} {
		store := NewGuideStore(dir)
		owner, _ := workspace.AccountScope("76561197960265729")
		other, _ := workspace.AccountScope("76561197960265730")
		target := createGuideFixture(t, store, owner)
		public := createGuideFixture(t, store, workspace.PublicScope())
		edit := workspace.Edit[guide.Patch]{ExpectedRevision: 1, RequestID: "edit", Operation: guide.Patch{DeleteChapterIDs: []string{"start"}}}
		for _, caller := range []workspace.Scope{other, workspace.PublicScope(), {}} {
			if _, _, err := store.Read(caller, target); !errors.Is(err, workspace.ErrScope) {
				t.Fatalf("cross-scope read: %v", err)
			}
			if _, _, err := store.Apply(caller, target, edit); !errors.Is(err, workspace.ErrScope) {
				t.Fatalf("cross-scope write: %v", err)
			}
		}
		player := workspace.Edit[guide.PlayerEdit]{ExpectedRevision: 1, RequestID: "note", Operation: guide.PlayerEdit{Note: &guide.PersonalNote{ID: "new", Body: "My words"}}}
		if _, committed, err := store.EditPlayer(owner, target, player); err != nil || !committed {
			t.Fatalf("add note: %v", err)
		}
		original, committed, err := store.Apply(owner, target, edit)
		if err != nil || !committed || original.Revision != 2 {
			t.Fatalf("reader changes invalidated content: %+v, %v", original, err)
		}
		if dir != "" {
			store = NewGuideStore(dir)
		}
		before, version, err := store.Read(owner, target)
		if err != nil || before.Revision != 2 || !before.PersonalNotes[0].Detached || before.PersonalNotes[1].Body != "My words" {
			t.Fatalf("unexpected state: %+v, %v", before, err)
		}
		if got, committed, err := store.Apply(owner, target, edit); err != nil || committed || !reflect.DeepEqual(got, original) {
			t.Fatalf("replay: %+v, %v", got, err)
		}
		edit.Operation = guide.Patch{DeleteChapterIDs: []string{"gone"}}
		if _, _, err := store.Apply(owner, target, edit); !errors.Is(err, workspace.ErrIdempotencyConflict) {
			t.Fatalf("reused request: %v", err)
		}
		edit.RequestID = "stale"
		var conflict *workspace.ErrRevisionConflict
		if _, _, err := store.Apply(owner, target, edit); !errors.As(err, &conflict) || conflict.Current != 2 || conflict.Expected != 1 {
			t.Fatalf("expected content conflict, got %v", err)
		}
		edit.ExpectedRevision = 2
		if _, _, err := store.Apply(owner, target, edit); !errors.Is(err, workspace.ErrNotFound) {
			t.Fatalf("invalid change: %v", err)
		}
		after, afterVersion, err := store.Read(owner, target)
		if err != nil || version != afterVersion || !reflect.DeepEqual(before, after) {
			t.Fatalf("failed edits modified snapshot: %v", err)
		}
		if shared, _, err := store.Read(workspace.PublicScope(), public); err != nil || shared.Revision != 1 {
			t.Fatalf("public record modified: %v", err)
		}
	}
}

func TestGuideStoreListSnapshot(t *testing.T) {
	owner, err := workspace.AccountScope(fixtureID)
	requireStoreOK(t, err)
	other, err := workspace.AccountScope(fixtureID2)
	requireStoreOK(t, err)
	for _, dir := range []string{"", t.TempDir()} {
		store := NewGuideStore(dir)
		createGuideFixture(t, store, other)
		createGuideFixture(t, store, workspace.PublicScope())
		book := guideFixture()
		book.PatchReviews = []guide.PatchReview{{PatchID: guide.PatchID{GID: "123", Date: 1}, Title: "Patch", CandidateIDs: []string{"hidden_boss", "wind"}}}
		for _, appID := range []uint32{77, 99} {
			book.AppID = appID
			ref, err := guideRef(owner, appID)
			requireStoreOK(t, err)
			_, _, err = store.Create(owner, ref, "create", book)
			requireStoreOK(t, err)
		}
		guides, err := store.List(owner)
		requireStoreOK(t, err)
		if len(guides) != 2 {
			t.Fatalf("listed %d guides, want only the two owned guides", len(guides))
		}
		for _, snapshot := range guides {
			view := snapshot.queries.view
			if view.AppID != snapshot.book.AppID || view.AppID == 42 || view.Revision != snapshot.book.Revision ||
				!reflect.DeepEqual(snapshot.book.PatchReviews, book.PatchReviews) || !slices.Equal(snapshot.queries.reviews[0].CandidateIDs, []string{"wind"}) {
				t.Fatalf("mismatched scope, revision or spoiler projection: %+v", snapshot)
			}
		}
	}
}

func TestGuideStoreListDuringAtomicReplacement(t *testing.T) {
	dir := t.TempDir()
	owner := workspace.PublicScope()
	store := NewGuideStore(dir)
	file := local.New[workspace.RecordEnvelope[guideRecord]](dir, "guides-v2")
	write := func(revision workspace.Revision) error {
		return file.Update(func(entries map[string]workspace.RecordEnvelope[guideRecord]) (bool, error) {
			for _, appID := range []uint32{42, 43} {
				ref, err := guideRef(owner, appID)
				if err != nil {
					return false, err
				}
				book := guideFixture()
				book.AppID, book.Revision = appID, revision
				entries[ref.String()] = workspace.RecordEnvelope[guideRecord]{Revision: revision, Value: guideRecord{Guide: book}}
			}
			return true, nil
		})
	}
	requireStoreOK(t, write(1))
	var writers sync.WaitGroup
	writers.Go(func() {
		for revision := workspace.Revision(2); revision <= 20; revision++ {
			if err := write(revision); err != nil {
				t.Error(err)
				return
			}
		}
	})
	defer writers.Wait()
	for range 40 {
		guides, err := store.List(owner)
		requireStoreOK(t, err)
		if len(guides) != 2 || guides[0].book.Revision != guides[1].book.Revision ||
			guides[0].queries.view.Revision != guides[0].book.Revision || guides[1].queries.view.Revision != guides[1].book.Revision {
			t.Fatalf("list mixed snapshots: %+v", guides)
		}
	}
}

func TestGuideStoreConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	owner := workspace.PublicScope()
	target := createGuideFixture(t, NewGuideStore(dir), owner)
	var writers sync.WaitGroup
	var commits atomic.Int32
	for index := range 8 {
		writers.Go(func() {
			edit := workspace.Edit[guide.Patch]{ExpectedRevision: 1, RequestID: fmt.Sprintf("edit_%d", index), Operation: guide.Patch{DeleteChapterIDs: []string{"start"}}}
			_, committed, err := NewGuideStore(dir).Apply(owner, target, edit)
			var conflict *workspace.ErrRevisionConflict
			if committed && err == nil {
				commits.Add(1)
			} else if !errors.As(err, &conflict) {
				t.Errorf("unexpected result: %v", err)
			}
		})
	}
	writers.Wait()
	if commits.Load() != 1 {
		t.Fatalf("committed %d writers", commits.Load())
	}
}
