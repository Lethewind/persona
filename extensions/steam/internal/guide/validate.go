package guide

import (
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

const MaxBytes = 512 << 10

type ids map[string]bool

func (seen ids) add(id string) bool {
	if !text(id, 128) || seen[id] {
		return false
	}
	seen[id] = true
	return true
}

func (seen ids) containsAll(refs []string) bool {
	return !slices.ContainsFunc(refs, func(id string) bool { return !seen[id] })
}

func text(value string, limit int) bool {
	return strings.TrimSpace(value) != "" && utf8.ValidString(value) && utf8.RuneCountInString(value) <= limit
}

func (kind Kind) Valid() bool {
	switch kind {
	case Mechanic, Item, Boss, Character, Quest, General:
		return true
	}
	return false
}

func (book Guide) Validate() error {
	if book.AppID == 0 || !text(book.GameName, 160) || book.Revision == 0 {
		return errors.New("invalid guide identity or revision")
	}
	if len(book.Stages) > 64 || len(book.Chapters) > 128 || len(book.Entries) > 1024 || len(book.Builds) > 128 ||
		len(book.Tables) > 32 || len(book.Drills) > 128 || len(book.Sources) > 256 {
		return errors.New("guide exceeds item limits")
	}
	stages, sources, chapters, entries, linked := ids{}, ids{}, ids{}, ids{}, ids{}
	for _, stage := range book.Stages {
		if !stages.add(stage.ID) || !text(stage.Title, 160) {
			return errors.New("invalid guide stage")
		}
	}
	if book.unlocked() == 0 {
		return errors.New("invalid current stage or spoiler policy")
	}
	for _, source := range book.Sources {
		link, err := url.Parse(source.URL)
		if !sources.add(source.ID) || !text(source.Title, 160) || source.Stage != "" && !stages[source.Stage] ||
			err != nil || link.Scheme != "https" || link.Hostname() == "" || link.User != nil {
			return errors.New("invalid guide source or HTTPS URL")
		}
	}
	for _, entry := range book.Entries {
		if !workspace.ObjectID(entry.ID).Valid() || !linked.add(entry.ID) || !entry.Kind.Valid() || !stages[entry.Stage] ||
			!text(entry.Title, 160) || !sources.containsAll(entry.SourceRefs) || entry.Revision == 0 || entry.Revision > book.Revision ||
			len(entry.RelatedIDs) > 64 || len(entry.Aliases) > 32 || utf8.RuneCountInString(entry.Summary) > 512 || len(entry.Body) > 48<<10 {
			return errors.New("invalid wiki entry")
		}
		entries[entry.ID] = true
	}
	for _, build := range book.Builds {
		if !workspace.ObjectID(build.ID).Valid() || !linked.add(build.ID) || !stages[build.Stage] || !text(build.Name, 160) ||
			!text(build.Idea, 2000) || !entries.containsAll(build.EntryIDs) {
			return errors.New("invalid guide build")
		}
	}
	for _, entry := range book.Entries {
		if !linked.containsAll(entry.RelatedIDs) || slices.Contains(entry.RelatedIDs, entry.ID) {
			return errors.New("invalid wiki relation")
		}
	}
	for _, chapter := range book.Chapters {
		if !chapters.add(chapter.ID) || !text(chapter.Title, 160) || !stages[chapter.Stage] || !text(chapter.Body, 12000) ||
			!entries.containsAll(chapter.EntryIDs) || !sources.containsAll(chapter.SourceRefs) {
			return errors.New("invalid guide chapter")
		}
	}
	tables := ids{}
	for _, table := range book.Tables {
		if !tables.add(table.ID) || !stages[table.Stage] || !text(table.Title, 160) || len(table.Columns) == 0 ||
			len(table.Columns) > 16 || len(table.Rows) > 512 || slices.ContainsFunc(table.Columns, func(label string) bool { return !text(label, 128) }) {
			return errors.New("invalid reference table")
		}
		rows := ids{}
		for _, row := range table.Rows {
			if !rows.add(row.ID) || len(row.Cells) != len(table.Columns) || row.EntryRef != "" && !entries[row.EntryRef] {
				return errors.New("invalid reference row")
			}
		}
	}
	drills := ids{}
	for _, drill := range book.Drills {
		if !drills.add(drill.ID) || !stages[drill.Stage] || !text(drill.Title, 160) || !text(drill.Prompt, 2000) ||
			len(drill.Choices) < 2 || drill.AnswerIndex < 0 || drill.AnswerIndex >= len(drill.Choices) {
			return errors.New("invalid guide drill")
		}
	}
	notes := ids{}
	for _, note := range book.PersonalNotes {
		if !notes.add(note.ID) || !text(note.Body, 12000) || note.EntryID != "" && !entries[note.EntryID] ||
			note.ChapterID != "" && !chapters[note.ChapterID] || note.EntryID != "" && note.ChapterID != "" ||
			note.Detached && (note.EntryID != "" || note.ChapterID != "") {
			return errors.New("invalid personal note or attachment")
		}
	}
	seen := make(map[PatchID]bool)
	for _, review := range book.PatchReviews {
		if seen[review.PatchID] || review.GID == "" || review.Date <= 0 || !text(review.Title, 512) || !entries.containsAll(review.CandidateIDs) {
			return errors.New("invalid patch review")
		}
		seen[review.PatchID] = true
		candidates, reviewed := ids{}, ids{}
		for _, id := range review.CandidateIDs {
			if !candidates.add(id) {
				return errors.New("duplicate patch candidate")
			}
		}
		for _, id := range review.ReviewedIDs {
			if !candidates[id] || !reviewed.add(id) {
				return errors.New("reviewed entry is not a patch candidate")
			}
		}
	}
	raw, err := json.Marshal(book)
	if err != nil || len(raw) > MaxBytes {
		return errors.New("guide exceeds JSON capacity or cannot be encoded")
	}
	return nil
}
