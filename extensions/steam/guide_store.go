package main

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/guide"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

type guideRecord struct {
	guide.Guide
	ImportedFrom string               `json:"imported_from,omitempty"`
	ContentBases []workspace.Revision `json:"content_bases,omitempty"`
}

type GuideStore struct {
	records *workspace.Store[guideRecord]
}

func NewGuideStore(dataDir string) *GuideStore {
	return &GuideStore{records: workspace.NewStore[guideRecord](dataDir, "guides-v2")}
}

func guideRef(scope workspace.Scope, appID uint32) (workspace.ObjectRef, error) {
	if appID == 0 {
		return workspace.ObjectRef{}, workspace.ErrObjectRef
	}
	return workspace.NewObjectRef(scope, "guide", workspace.ObjectID(appIDText(appID)))
}

func checkGuideRef(caller workspace.Scope, target workspace.ObjectRef) error {
	if !workspace.SameScope(caller, target.Scope()) {
		return workspace.ErrScope
	}
	appID, err := strconv.ParseUint(string(target.ID()), 10, 32)
	if err != nil || appID == 0 || target.Kind() != "guide" || appIDText(uint32(appID)) != string(target.ID()) {
		return workspace.ErrObjectRef
	}
	return nil
}

func (record guideRecord) validFor(target workspace.ObjectRef, version workspace.Revision) bool {
	return appIDText(record.AppID) == string(target.ID()) && record.Revision <= version && record.Validate() == nil
}

func (store *GuideStore) load(caller workspace.Scope, target workspace.ObjectRef) (guideRecord, workspace.Revision, error) {
	if err := checkGuideRef(caller, target); err != nil {
		return guideRecord{}, 0, err
	}
	record, version, err := store.records.Read(caller, target)
	if err != nil {
		return guideRecord{}, 0, err
	}
	if !record.validFor(target, version) {
		return guideRecord{}, 0, errors.New("invalid stored guide")
	}
	return record, version, nil
}

func (store *GuideStore) Read(caller workspace.Scope, target workspace.ObjectRef) (guide.Guide, workspace.Revision, error) {
	record, version, err := store.load(caller, target)
	return record.Guide, version, err
}

type guideSnapshot struct {
	book    guide.Guide
	queries guideQueries
}

func (store *GuideStore) List(scope workspace.Scope) ([]guideSnapshot, error) {
	var guides []guideSnapshot
	err := store.records.ViewScope(scope, func(target workspace.ObjectRef, record guideRecord, version workspace.Revision) {
		if checkGuideRef(scope, target) == nil && record.validFor(target, version) {
			guides = append(guides, guideSnapshot{book: record.Guide, queries: queriesForGuide(record.Guide)})
		}
	})
	return guides, err
}

func (store *GuideStore) Create(caller workspace.Scope, target workspace.ObjectRef, requestID string, book guide.Guide) (workspace.ChangeSummary, bool, error) {
	return store.create(caller, target, requestID, guideRecord{Guide: book})
}

func (store *GuideStore) create(caller workspace.Scope, target workspace.ObjectRef, requestID string, initial guideRecord) (workspace.ChangeSummary, bool, error) {
	if err := checkGuideRef(caller, target); err != nil {
		return workspace.ChangeSummary{}, false, err
	}
	if string(target.ID()) != appIDText(initial.AppID) || initial.Revision != 1 {
		return workspace.ChangeSummary{}, false, workspace.ErrObjectRef
	}
	edit := workspace.Edit[guideRecord]{RequestID: requestID, Operation: initial}
	return workspace.Commit(store.records, caller, target, edit, func(record *guideRecord, value guideRecord) (workspace.ChangeSummary, error) {
		if err := value.Validate(); err != nil {
			return workspace.ChangeSummary{}, err
		}
		*record = value
		return workspace.ChangeSummary{ChangedIDs: []workspace.ObjectID{target.ID()}, Summary: "Create guide"}, nil
	})
}

func (store *GuideStore) EditPlayer(caller workspace.Scope, target workspace.ObjectRef, edit workspace.Edit[guide.PlayerEdit]) (workspace.ChangeSummary, bool, error) {
	if err := checkGuideRef(caller, target); err != nil {
		return workspace.ChangeSummary{}, false, err
	}
	return workspace.Commit(store.records, caller, target, edit, func(record *guideRecord, change guide.PlayerEdit) (workspace.ChangeSummary, error) {
		if record.Revision == 0 || appIDText(record.AppID) != string(target.ID()) {
			return workspace.ChangeSummary{}, workspace.ErrNotFound
		}
		updated, err := record.EditPlayer(change)
		if err != nil {
			return workspace.ChangeSummary{}, err
		}
		record.Guide = updated
		return workspace.ChangeSummary{ChangedIDs: []workspace.ObjectID{target.ID()}, Summary: "Update player records"}, nil
	})
}

func (record guideRecord) storageBase(expected, version workspace.Revision) (workspace.Revision, error) {
	if expected == record.Revision {
		return version, nil
	}
	if expected < record.Revision && record.Revision-expected <= workspace.Revision(len(record.ContentBases)) {
		return record.ContentBases[len(record.ContentBases)-int(record.Revision-expected)], nil
	}
	return 0, workspace.CheckRevision(record.Revision, expected)
}

func commitGuide[Op any](store *GuideStore, caller workspace.Scope, target workspace.ObjectRef, edit workspace.Edit[Op],
	apply func(guide.Guide, Op) (guide.Guide, string, error)) (workspace.ChangeSummary, bool, error) {
	before, version, err := store.load(caller, target)
	if err != nil {
		return workspace.ChangeSummary{}, false, err
	}
	for {
		result, committed, err := commitGuideVersion(store, caller, target, before, version, edit, apply)
		var conflict *workspace.ErrRevisionConflict
		if !errors.As(err, &conflict) {
			return result, committed, err
		}
		if before.Revision != edit.ExpectedRevision || conflict.Current == version {
			return workspace.ChangeSummary{}, false, &workspace.ErrRevisionConflict{Current: before.Revision, Expected: edit.ExpectedRevision}
		}
		current, currentVersion, err := store.load(caller, target)
		if err != nil {
			return workspace.ChangeSummary{}, false, err
		}
		if err := workspace.CheckRevision(current.Revision, edit.ExpectedRevision); err != nil {
			return workspace.ChangeSummary{}, false, err
		}
		before, version = current, currentVersion
	}
}

func commitGuideVersion[Op any](store *GuideStore, caller workspace.Scope, target workspace.ObjectRef, before guideRecord, version workspace.Revision,
	edit workspace.Edit[Op], apply func(guide.Guide, Op) (guide.Guide, string, error)) (workspace.ChangeSummary, bool, error) {
	base, err := before.storageBase(edit.ExpectedRevision, version)
	if err != nil {
		return workspace.ChangeSummary{}, false, err
	}
	write := workspace.Edit[workspace.Edit[Op]]{ExpectedRevision: base, RequestID: edit.RequestID, Operation: edit}
	result, committed, err := workspace.Commit(store.records, caller, target, write, func(record *guideRecord, change workspace.Edit[Op]) (workspace.ChangeSummary, error) {
		if err := workspace.CheckRevision(record.Revision, change.ExpectedRevision); err != nil {
			return workspace.ChangeSummary{}, err
		}
		updated, summary, err := apply(record.Guide, change.Operation)
		if err != nil {
			return workspace.ChangeSummary{}, err
		}
		record.Guide = updated
		const receiptDepth = 32
		record.ContentBases = append(record.ContentBases, base)
		record.ContentBases = record.ContentBases[max(0, len(record.ContentBases)-receiptDepth):]
		return workspace.ChangeSummary{ChangedIDs: []workspace.ObjectID{target.ID()}, Summary: summary}, nil
	})
	if err == nil {
		result.Revision = edit.ExpectedRevision + 1
	}
	return result, committed, err
}

func (store *GuideStore) Apply(caller workspace.Scope, target workspace.ObjectRef, edit workspace.Edit[guide.Patch]) (workspace.ChangeSummary, bool, error) {
	return commitGuide(store, caller, target, edit, func(book guide.Guide, patch guide.Patch) (guide.Guide, string, error) {
		updated, err := book.Apply(edit.ExpectedRevision, patch, time.Now())
		return updated, "Revise guide items", err
	})
}

func (store *GuideStore) Rebuild(caller workspace.Scope, target workspace.ObjectRef, edit workspace.Edit[guide.Content], confirmed bool) (workspace.ChangeSummary, bool, error) {
	if !confirmed {
		return workspace.ChangeSummary{}, false, errors.New("guide rebuild not confirmed")
	}
	return commitGuide(store, caller, target, edit, func(book guide.Guide, content guide.Content) (guide.Guide, string, error) {
		updated, err := book.Rebuild(edit.ExpectedRevision, content, confirmed, time.Now())
		return updated, "Rebuild generated guide content", err
	})
}

func deduplicateLegacyIDs[Item any](items []Item, id func(*Item) *string) {
	counts := make(map[string]int, len(items))
	for index := range items {
		counts[*id(&items[index])] = 0
	}
	for index := range items {
		field := id(&items[index])
		base := *field
		counts[base]++
		if counts[base] == 1 {
			continue
		}
		for {
			candidate := base + "-" + strconv.Itoa(counts[base])
			if _, reserved := counts[candidate]; !reserved {
				*field = candidate
				break
			}
			counts[base]++
		}
	}
}

func ConvertLegacyTopic(topic GameTopic, targetScope workspace.Scope) (workspace.ObjectRef, guide.Guide, error) {
	ref, err := guideRef(targetScope, topic.AppID)
	if err != nil {
		return workspace.ObjectRef{}, guide.Guide{}, err
	}
	const stage = "legacy"
	topic = topic.clone()
	book := guide.Guide{
		AppID: topic.AppID, GameName: topic.GameName, UpdatedAt: topic.UpdatedAt, Revision: 1,
		Content:     guide.Content{Stages: []guide.Stage{{ID: stage, Title: topic.GameName}}, Subtitle: topic.Subtitle, Tags: topic.Tags, Modules: topic.Modules},
		ReaderState: guide.ReaderState{CurrentStage: stage, SpoilerPolicy: guide.CurrentStageOnly, Pinned: topic.Pinned, LastReadAt: topic.LastReadAt},
	}
	if topic.LastSyncedNewsAt > 0 {
		book.NewsCheckedAt = time.Unix(topic.LastSyncedNewsAt, 0).UTC()
	}
	for _, section := range topic.Sections {
		id := section.ID
		if id == "" {
			id = "legacy-" + topicDigest([]string{section.Kind, section.Title, section.Markdown})
		}
		book.Chapters = append(book.Chapters, guide.Chapter{ID: id, Stage: stage, Kind: section.Kind, Title: section.Title, Body: section.Markdown, UpdatedAt: section.UpdatedAt})
		if id == topic.LastSectionID {
			book.ReaderState.LastChapterID = id
		}
	}
	for _, table := range topic.Tables {
		if table.ID == "" {
			table.ID = "legacy-" + topicDigest(table)
		}
		converted := guide.ReferenceTable{ID: table.ID, Stage: stage, Title: table.Title, Tags: table.Tags, Columns: table.Columns}
		occurrences := make(map[string]int)
		for _, cells := range table.Rows {
			digest := topicDigest(append([]string{table.ID}, cells...))
			occurrences[digest]++
			id := fmt.Sprintf("row-%s-%d", digest, occurrences[digest])
			converted.Rows = append(converted.Rows, guide.ReferenceRow{ID: id, Cells: cells})
		}
		book.Tables = append(book.Tables, converted)
	}
	for _, drill := range topic.Drills {
		id := drill.ID
		if id == "" {
			id = "legacy-" + topicDigest(drill)
		}
		book.Drills = append(book.Drills, guide.Drill{ID: id, Stage: stage, Title: drill.Title, Prompt: drill.Prompt, Choices: drill.Choices,
			AnswerIndex: drill.AnswerIndex, Explanation: drill.Explanation, Difficulty: drill.Difficulty})
	}
	for id, stats := range topic.DrillStats {
		if book.DrillStats == nil {
			book.DrillStats = make(map[string]guide.DrillProgress)
		}
		book.DrillStats[id] = guide.DrillProgress(stats)
	}
	for _, source := range topic.Sources {
		if link, err := url.Parse(source.URL); err == nil && link.User != nil {
			link.User = nil
			source.URL = link.String()
		}
		book.Sources = append(book.Sources, guide.Source{ID: "source-" + topicDigest(source.URL), Stage: stage, Title: source.Title, URL: source.URL, Note: source.Note})
	}
	deduplicateLegacyIDs(book.Chapters, func(chapter *guide.Chapter) *string { return &chapter.ID })
	deduplicateLegacyIDs(book.Tables, func(table *guide.ReferenceTable) *string { return &table.ID })
	deduplicateLegacyIDs(book.Drills, func(drill *guide.Drill) *string { return &drill.ID })
	deduplicateLegacyIDs(book.Sources, func(source *guide.Source) *string { return &source.ID })
	return ref, book, book.Validate()
}

func (store *GuideStore) ImportLegacy(topic GameTopic, targetScope workspace.Scope) (bool, error) {
	ref, book, err := ConvertLegacyTopic(topic, targetScope)
	if err != nil {
		return false, err
	}
	digest := topicDigest(topic)
	prior, _, err := store.load(targetScope, ref)
	if err == nil && prior.ImportedFrom == digest {
		return false, nil
	}
	if err != nil && !errors.Is(err, workspace.ErrNotFound) {
		return false, err
	}
	_, committed, err := store.create(targetScope, ref, "import-"+digest, guideRecord{Guide: book, ImportedFrom: digest})
	return committed, err
}
