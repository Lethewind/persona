package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/guide"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

type GuideTools struct {
	store  *GuideStore
	caller workspace.Scope
	target workspace.ObjectRef
}

type guideToolSummary struct {
	AppID         uint32             `json:"appid"`
	GameName      string             `json:"game_name"`
	Revision      workspace.Revision `json:"revision"`
	CurrentStage  string             `json:"current_stage"`
	LastChapterID string             `json:"last_chapter_id,omitempty"`
	Chapters      []guide.Hit        `json:"chapters"`
	ChapterCount  int                `json:"chapter_count"`
	EntryCount    int                `json:"entry_count"`
	SourceCount   int                `json:"source_count"`
}

func (queries guideQueries) Summary(offset int) guideToolSummary {
	view := queries.view
	result := guideToolSummary{AppID: view.AppID, GameName: view.GameName, Revision: view.Revision, CurrentStage: view.CurrentStage,
		LastChapterID: view.LastChapterID, ChapterCount: len(view.Chapters), EntryCount: len(view.Entries), SourceCount: len(view.Sources)}
	start := min(max(0, offset), len(view.Chapters))
	for _, chapter := range view.Chapters[start:min(start+guide.MaxPage, len(view.Chapters))] {
		result.Chapters = append(result.Chapters, guide.Hit{ID: chapter.ID, Title: chapter.Title, Kind: "chapter"})
	}
	return result
}

const maxGuideToolBytes = 64 << 10

func (tools GuideTools) Read(operation string, raw json.RawMessage) (any, error) {
	if len(raw) > 4096 || !utf8.Valid(raw) {
		return nil, errors.New("invalid guide query")
	}
	queries, err := tools.store.Queries(tools.caller, tools.target)
	if err != nil {
		return nil, err
	}
	var result any
	switch operation {
	case "summary":
		var args struct {
			Offset int `json:"offset"`
		}
		if !decodeArgs(raw, &args) || args.Offset < 0 {
			return nil, errors.New("invalid guide summary offset")
		}
		result = queries.Summary(args.Offset)
	case "chapter", "entry":
		var args struct {
			ID string `json:"id"`
		}
		if !decodeArgs(raw, &args) || args.ID == "" {
			return nil, errors.New("missing guide item ID")
		}
		if operation == "chapter" {
			result, err = queries.Chapter(args.ID)
		} else {
			result, err = queries.Entry(args.ID)
		}
	case "search":
		var query guide.Query
		if !decodeArgs(raw, &query) || query.Offset < 0 || query.Limit < 0 || query.Kind != "" && !query.Kind.Valid() || utf8.RuneCountInString(query.Keyword) > maxQueryRunes {
			return nil, errors.New("invalid wiki query")
		}
		result = queries.Search(query)
	default:
		return nil, errors.New("unsupported guide read")
	}
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > maxGuideToolBytes {
		return nil, errors.New("guide result exceeds read limit")
	}
	return result, nil
}

type guideProposal struct {
	BaseRevision workspace.Revision `json:"base_revision"`
	RequestID    string             `json:"request_id"`
	Patch        guide.Patch        `json:"patch"`
}

type guideApproval struct {
	Summary  string `json:"summary"`
	target   workspace.ObjectRef
	proposal guideProposal
	stage    string
	policy   guide.SpoilerPolicy
}

func (tools GuideTools) Describe(raw json.RawMessage) (guideApproval, error) {
	var proposal guideProposal
	if len(raw) > maxGuideToolBytes || !utf8.Valid(raw) || !decodeArgs(raw, &proposal) || proposal.BaseRevision == 0 || !workspace.ObjectID(proposal.RequestID).Valid() {
		return guideApproval{}, errors.New("expected a bounded guide patch, base_revision and request_id")
	}
	patch := proposal.Patch
	count := patch.ContentChanges()
	if patch.Review != nil {
		count += len(patch.Review.EntryIDs)
	}
	if count == 0 || count > 16 {
		return guideApproval{}, errors.New("a guide proposal requires 1 to 16 changes")
	}
	book, _, err := tools.store.Read(tools.caller, tools.target)
	if err != nil {
		return guideApproval{}, err
	}
	if _, err := book.ApplyVisible(proposal.BaseRevision, patch, time.Now()); err != nil {
		return guideApproval{}, err
	}
	var changes []string
	for _, chapter := range patch.Chapters {
		changes = append(changes, fmt.Sprintf("chapter %q (%q)", chapter.Title, chapter.ID))
	}
	for _, entry := range patch.Entries {
		changes = append(changes, fmt.Sprintf("%s %q (%s)", entry.Kind, entry.Title, entry.ID))
	}
	for _, build := range patch.Builds {
		changes = append(changes, fmt.Sprintf("build %q (%s)", build.Name, build.ID))
	}
	for _, change := range patch.Rows {
		changes = append(changes, fmt.Sprintf("table %q row %q", change.TableID, change.Row.ID))
	}
	for _, source := range patch.Sources {
		changes = append(changes, fmt.Sprintf("source %q (%q)", source.Title, source.ID))
	}
	for _, drill := range patch.Drills {
		changes = append(changes, fmt.Sprintf("exercise %q (%q)", drill.Title, drill.ID))
	}
	if patch.Review != nil {
		changes = append(changes, fmt.Sprintf("mark reviewed for update %q: %s", patch.Review.GID, strings.Join(patch.Review.EntryIDs, ", ")))
	}
	summary := fmt.Sprintf("Revise %q (AppID %d, revision %d): %s. Keep personal notes, favorites and reading progress.", book.GameName, book.AppID, book.Revision, strings.Join(changes, "; "))
	return guideApproval{Summary: summary, target: tools.target, proposal: proposal, stage: book.ReaderState.CurrentStage, policy: book.ReaderState.SpoilerPolicy}, nil
}

func (tools GuideTools) Apply(approval guideApproval, confirmed bool) (workspace.ChangeSummary, bool, error) {
	if !confirmed || approval.target != tools.target || approval.Summary == "" {
		return workspace.ChangeSummary{}, false, errors.New("guide changes require approval for this object")
	}
	proposal := approval.proposal
	edit := workspace.Edit[guide.Patch]{RequestID: proposal.RequestID, ExpectedRevision: proposal.BaseRevision, Operation: proposal.Patch}
	return commitGuide(tools.store, tools.caller, tools.target, edit, func(book guide.Guide, patch guide.Patch) (guide.Guide, string, error) {
		if book.ReaderState.CurrentStage != approval.stage || book.ReaderState.SpoilerPolicy != approval.policy {
			return guide.Guide{}, "", errors.New("guide visibility changed; review the proposal again")
		}
		updated, err := book.ApplyVisible(proposal.BaseRevision, patch, time.Now())
		return updated, "Applied approved guide changes", err
	})
}
