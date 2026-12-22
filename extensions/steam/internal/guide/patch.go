package guide

import (
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

type Patch struct {
	Chapters         []Chapter  `json:"chapters,omitempty"`
	Entries          []Entry    `json:"entries,omitempty"`
	Builds           []Build    `json:"builds,omitempty"`
	Rows             []RowPatch `json:"rows,omitempty"`
	Sources          []Source   `json:"sources,omitempty"`
	Drills           []Drill    `json:"drills,omitempty"`
	DeleteChapterIDs []string   `json:"delete_chapter_ids,omitempty"`
	DeleteEntryIDs   []string   `json:"delete_entry_ids,omitempty"`
	Review           *Review    `json:"review,omitempty"`
}

type RowPatch struct {
	TableID string       `json:"table_id"`
	Row     ReferenceRow `json:"row"`
	Delete  bool         `json:"delete,omitempty"`
}

type PlayerEdit struct {
	Reader *ReaderState  `json:"reader,omitempty"`
	Note   *PersonalNote `json:"note,omitempty"`
}

func (book Guide) EditPlayer(edit PlayerEdit) (Guide, error) {
	if edit.Reader == nil && edit.Note == nil {
		return Guide{}, errors.New("missing player change")
	}
	if edit.Reader != nil {
		prior := book.ReaderState
		book.ReaderState = *edit.Reader
		view := book.Project()
		if edit.Reader.LastChapterID != prior.LastChapterID && edit.Reader.LastChapterID != view.LastChapterID {
			return Guide{}, workspace.ErrNotFound
		}
		for _, id := range edit.Reader.FavoriteIDs {
			if !slices.Contains(prior.FavoriteIDs, id) && !slices.ContainsFunc(view.Entries, func(entry Entry) bool { return entry.ID == id }) {
				return Guide{}, workspace.ErrNotFound
			}
		}
	}
	if edit.Note != nil {
		var err error
		book.PersonalNotes, err = merge(book.PersonalNotes, []PersonalNote{*edit.Note}, nil, func(note PersonalNote) string { return note.ID })
		if err != nil {
			return Guide{}, err
		}
	}
	return book, book.Validate()
}

func (patch Patch) ContentChanges() int {
	return len(patch.Chapters) + len(patch.Entries) + len(patch.Builds) + len(patch.Rows) + len(patch.Sources) +
		len(patch.Drills) + len(patch.DeleteChapterIDs) + len(patch.DeleteEntryIDs)
}

func merge[Item any](prior, changes []Item, remove []string, key func(Item) string) ([]Item, error) {
	if len(changes)+len(remove) == 0 {
		return prior, nil
	}
	deleted, touched := ids{}, ids{}
	for _, id := range remove {
		if !deleted.add(id) {
			return nil, errors.New("invalid or duplicate deletion")
		}
	}
	result := filter(prior, func(item Item) bool { return !deleted[key(item)] })
	if len(result)+len(remove) != len(prior) {
		return nil, workspace.ErrNotFound
	}
	for _, item := range changes {
		id := key(item)
		if !touched.add(id) || deleted[id] {
			return nil, errors.New("invalid or conflicting patch ID")
		}
		index := slices.IndexFunc(result, func(old Item) bool { return key(old) == id })
		if index < 0 {
			result = append(result, item)
		} else {
			result[index] = item
		}
	}
	return result, nil
}

func (book Guide) Apply(expected workspace.Revision, patch Patch, now time.Time) (Guide, error) {
	if err := workspace.CheckRevision(book.Revision, expected); err != nil {
		return Guide{}, err
	}
	if patch.ContentChanges() == 0 && patch.Review == nil {
		return Guide{}, errors.New("empty guide patch")
	}
	next := book
	next.Revision++
	if patch.ContentChanges() > 0 {
		next.UpdatedAt = now.UTC()
		if err := next.mergeContent(patch); err != nil {
			return Guide{}, err
		}
		next.reconcile(book)
	}
	if patch.Review != nil {
		if err := next.checkEntries(*patch.Review); err != nil {
			return Guide{}, err
		}
	}
	return next, next.Validate()
}

func (book *Guide) mergeContent(patch Patch) error {
	var err error
	chapters := slices.Clone(patch.Chapters)
	for index := range chapters {
		chapters[index].UpdatedAt = book.UpdatedAt
	}
	book.Chapters, err = merge(book.Chapters, chapters, patch.DeleteChapterIDs, func(item Chapter) string { return item.ID })
	if err != nil {
		return err
	}
	entries := slices.Clone(patch.Entries)
	for index := range entries {
		entries[index].Revision = book.Revision
	}
	book.Entries, err = merge(book.Entries, entries, patch.DeleteEntryIDs, func(item Entry) string { return item.ID })
	if err != nil {
		return err
	}
	book.Builds, err = merge(book.Builds, patch.Builds, nil, func(item Build) string { return item.ID })
	if err != nil {
		return err
	}
	book.Sources, err = merge(book.Sources, patch.Sources, nil, func(item Source) string { return item.ID })
	if err != nil {
		return err
	}
	book.Drills, err = merge(book.Drills, patch.Drills, nil, func(item Drill) string { return item.ID })
	if err != nil {
		return err
	}
	if len(patch.DeleteEntryIDs) > 0 {
		book.unlink(patch.DeleteEntryIDs)
	}
	if len(patch.Rows) > 0 {
		book.Tables = slices.Clone(book.Tables)
		seen := make(map[[2]string]bool)
		for _, op := range patch.Rows {
			key := [2]string{op.TableID, op.Row.ID}
			if seen[key] {
				return errors.New("duplicate row patch")
			}
			seen[key] = true
			index := slices.IndexFunc(book.Tables, func(table ReferenceTable) bool { return table.ID == op.TableID })
			if index < 0 {
				return workspace.ErrNotFound
			}
			var remove []string
			set := []ReferenceRow{op.Row}
			if op.Delete {
				remove, set = []string{op.Row.ID}, nil
			}
			table := &book.Tables[index]
			table.Rows, err = merge(table.Rows, set, remove, func(row ReferenceRow) string { return row.ID })
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (book *Guide) unlink(deleted []string) {
	keep := func(id string) bool { return !slices.Contains(deleted, id) }
	book.Chapters = slices.Clone(book.Chapters)
	for index, chapter := range book.Chapters {
		book.Chapters[index].EntryIDs = filter(chapter.EntryIDs, keep)
	}
	book.Builds = slices.Clone(book.Builds)
	for index, build := range book.Builds {
		book.Builds[index].EntryIDs = filter(build.EntryIDs, keep)
	}
	for index, entry := range book.Entries {
		refs := filter(entry.RelatedIDs, keep)
		if len(refs) != len(entry.RelatedIDs) {
			book.Entries[index].RelatedIDs = refs
			book.Entries[index].Revision = book.Revision
		}
	}
}

func (book Guide) Rebuild(expected workspace.Revision, content Content, confirmed bool, now time.Time) (Guide, error) {
	if !confirmed {
		return Guide{}, errors.New("rebuilding a guide requires explicit confirmation")
	}
	if err := workspace.CheckRevision(book.Revision, expected); err != nil {
		return Guide{}, err
	}
	next := book
	next.Content, next.UpdatedAt = content, now.UTC()
	next.Revision++
	next.Entries = slices.Clone(content.Entries)
	for index := range next.Entries {
		next.Entries[index].Revision = next.Revision
	}
	next.reconcile(book)
	return next, next.Validate()
}

func (book *Guide) reconcile(prior Guide) {
	chapters, entries := ids{}, ids{}
	for _, chapter := range book.Chapters {
		chapters[chapter.ID] = true
	}
	for _, entry := range book.Entries {
		entries[entry.ID] = true
	}
	book.PersonalNotes = slices.Clone(prior.PersonalNotes)
	for index, note := range book.PersonalNotes {
		if note.ChapterID != "" && !chapters[note.ChapterID] || note.EntryID != "" && !entries[note.EntryID] {
			note.ChapterID, note.EntryID, note.Detached = "", "", true
			book.PersonalNotes[index] = note
		}
	}
	book.DrillStats = maps.Clone(prior.DrillStats)
	for id := range book.DrillStats {
		old := slices.IndexFunc(prior.Drills, func(drill Drill) bool { return drill.ID == id })
		if old < 0 || !slices.ContainsFunc(book.Drills, func(drill Drill) bool {
			question := prior.Drills[old]
			return drill.ID == id && drill.Prompt == question.Prompt && drill.AnswerIndex == question.AnswerIndex && slices.Equal(drill.Choices, question.Choices)
		}) {
			delete(book.DrillStats, id)
		}
	}
	book.PatchReviews = slices.Clone(prior.PatchReviews)
	for index, review := range book.PatchReviews {
		book.PatchReviews[index].CandidateIDs = entries.only(review.CandidateIDs)
		book.PatchReviews[index].ReviewedIDs = entries.only(review.ReviewedIDs)
	}
}
