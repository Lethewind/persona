package guide

import (
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

func preserveLocked(refs, previous []string, locked ids) []string {
	return append(slices.Clone(refs), locked.only(previous)...)
}

func (book Guide) ApplyVisible(expected workspace.Revision, patch Patch, now time.Time) (Guide, error) {
	if err := workspace.CheckRevision(book.Revision, expected); err != nil {
		return Guide{}, err
	}
	if len(patch.DeleteEntryIDs)+len(patch.DeleteChapterIDs) != 0 {
		return Guide{}, errors.New("deletion is not an incremental tool operation")
	}
	view := book.Project()
	stages, locked, lockedSources := ids{}, ids{}, ids{}
	for _, stage := range view.Stages {
		stages[stage.ID] = true
	}
	for _, entry := range book.Entries {
		if !stages[entry.Stage] {
			locked[entry.ID] = true
		}
	}
	for _, build := range book.Builds {
		if !stages[build.Stage] {
			locked[build.ID] = true
		}
	}
	for _, source := range book.Sources {
		if !slices.ContainsFunc(view.Sources, func(item Source) bool { return source.ID == item.ID }) {
			lockedSources[source.ID] = true
		}
	}
	patch.Chapters = slices.Clone(patch.Chapters)
	for index, chapter := range patch.Chapters {
		if !stages[chapter.Stage] || len(locked.only(chapter.EntryIDs))+len(lockedSources.only(chapter.SourceRefs)) > 0 {
			return Guide{}, workspace.ErrNotFound
		}
		for _, old := range book.Chapters {
			if old.ID == chapter.ID {
				if !stages[old.Stage] {
					return Guide{}, workspace.ErrNotFound
				}
				patch.Chapters[index].EntryIDs = preserveLocked(chapter.EntryIDs, old.EntryIDs, locked)
				patch.Chapters[index].SourceRefs = preserveLocked(chapter.SourceRefs, old.SourceRefs, lockedSources)
			}
		}
	}
	patch.Entries = slices.Clone(patch.Entries)
	for index, entry := range patch.Entries {
		if !stages[entry.Stage] || locked[entry.ID] || len(locked.only(entry.RelatedIDs))+len(lockedSources.only(entry.SourceRefs)) > 0 {
			return Guide{}, workspace.ErrNotFound
		}
		for _, old := range book.Entries {
			if old.ID == entry.ID {
				patch.Entries[index].RelatedIDs = preserveLocked(entry.RelatedIDs, old.RelatedIDs, locked)
				patch.Entries[index].SourceRefs = preserveLocked(entry.SourceRefs, old.SourceRefs, lockedSources)
			}
		}
	}
	patch.Builds = slices.Clone(patch.Builds)
	for index, build := range patch.Builds {
		if !stages[build.Stage] || locked[build.ID] || len(locked.only(build.EntryIDs)) != 0 {
			return Guide{}, workspace.ErrNotFound
		}
		for _, old := range book.Builds {
			if old.ID == build.ID {
				patch.Builds[index].EntryIDs = preserveLocked(build.EntryIDs, old.EntryIDs, locked)
			}
		}
	}
	for _, change := range patch.Rows {
		if change.Delete || locked[change.Row.EntryRef] {
			return Guide{}, workspace.ErrNotFound
		}
		for _, table := range book.Tables {
			if table.ID == change.TableID && (!stages[table.Stage] || slices.ContainsFunc(table.Rows, func(row ReferenceRow) bool {
				return row.ID == change.Row.ID && locked[row.EntryRef]
			})) {
				return Guide{}, workspace.ErrNotFound
			}
		}
	}
	for _, source := range patch.Sources {
		if lockedSources[source.ID] || !stages[source.Stage] {
			return Guide{}, workspace.ErrNotFound
		}
	}
	for _, drill := range patch.Drills {
		if !stages[drill.Stage] || slices.ContainsFunc(book.Drills, func(old Drill) bool { return old.ID == drill.ID && !stages[old.Stage] }) {
			return Guide{}, workspace.ErrNotFound
		}
	}
	if patch.Review != nil && len(locked.only(patch.Review.EntryIDs)) != 0 {
		return Guide{}, workspace.ErrNotFound
	}
	return book.Apply(expected, patch, now)
}
