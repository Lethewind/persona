package guide

import (
	"slices"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

type View struct {
	AppID         uint32             `json:"appid"`
	GameName      string             `json:"game_name"`
	Revision      workspace.Revision `json:"revision"`
	CurrentStage  string             `json:"current_stage"`
	LastChapterID string             `json:"last_chapter_id,omitempty"`
	Stages        []Stage            `json:"stages"`
	Chapters      []Chapter          `json:"chapters"`
	Entries       []Entry            `json:"entries"`
	Builds        []Build            `json:"builds"`
	Tables        []ReferenceTable   `json:"tables"`
	Drills        []Drill            `json:"drills"`
	Sources       []Source           `json:"sources"`
}

func (book Guide) unlocked() int {
	index := slices.IndexFunc(book.Stages, func(stage Stage) bool { return stage.ID == book.ReaderState.CurrentStage })
	if index < 0 {
		return 0
	}
	switch book.ReaderState.SpoilerPolicy {
	case CurrentStageOnly:
		return index + 1
	case AllowNextStage:
		return min(index+2, len(book.Stages))
	case Unrestricted:
		return len(book.Stages)
	}
	return 0
}

func filter[Value any](values []Value, keep func(Value) bool) []Value {
	var result []Value
	for _, value := range values {
		if keep(value) {
			result = append(result, value)
		}
	}
	return result
}

func (allowed ids) only(refs []string) []string {
	return filter(refs, func(id string) bool { return allowed[id] })
}

func (book Guide) Project() View {
	view := View{AppID: book.AppID, GameName: book.GameName, Revision: book.Revision}
	count := book.unlocked()
	if count == 0 {
		return view
	}
	view.CurrentStage = book.ReaderState.CurrentStage
	view.Stages = slices.Clone(book.Stages[:count])
	stages, linked, sources := ids{}, ids{}, ids{}
	for _, stage := range view.Stages {
		stages[stage.ID] = true
	}
	used := ids{}
	for _, chapter := range book.Chapters {
		if stages[chapter.Stage] {
			for _, id := range chapter.SourceRefs {
				used[id] = true
			}
		}
	}
	for _, entry := range book.Entries {
		if stages[entry.Stage] {
			linked[entry.ID] = true
			for _, id := range entry.SourceRefs {
				used[id] = true
			}
			view.Entries = append(view.Entries, entry)
		}
	}
	for _, source := range book.Sources {
		if stages[source.Stage] || source.Stage == "" && (used[source.ID] || count == len(book.Stages)) {
			sources[source.ID] = true
			view.Sources = append(view.Sources, source)
		}
	}
	for _, chapter := range book.Chapters {
		if stages[chapter.Stage] {
			chapter.EntryIDs = linked.only(chapter.EntryIDs)
			chapter.SourceRefs = sources.only(chapter.SourceRefs)
			view.Chapters = append(view.Chapters, chapter)
			if chapter.ID == book.ReaderState.LastChapterID {
				view.LastChapterID = chapter.ID
			}
		}
	}
	for _, table := range book.Tables {
		if stages[table.Stage] {
			table.Rows = filter(table.Rows, func(row ReferenceRow) bool { return row.EntryRef == "" || linked[row.EntryRef] })
			view.Tables = append(view.Tables, table)
		}
	}
	view.Drills = filter(book.Drills, func(drill Drill) bool { return stages[drill.Stage] })
	for _, build := range book.Builds {
		if stages[build.Stage] {
			linked[build.ID] = true
			build.EntryIDs = linked.only(build.EntryIDs)
			view.Builds = append(view.Builds, build)
		}
	}
	for index, entry := range view.Entries {
		view.Entries[index].RelatedIDs = linked.only(entry.RelatedIDs)
		view.Entries[index].SourceRefs = sources.only(entry.SourceRefs)
	}
	return view
}
