package main

import (
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/guide"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

type guideQueries struct {
	view    guide.View
	reviews []projectedReview
}

type projectedReview struct {
	guide.PatchReview
	complete bool
}

func (store *GuideStore) Queries(caller workspace.Scope, target workspace.ObjectRef) (guideQueries, error) {
	book, _, err := store.Read(caller, target)
	if err != nil {
		return guideQueries{}, err
	}
	return queriesForGuide(book), nil
}

func queriesForGuide(book guide.Guide) guideQueries {
	view := book.Project()
	visible := make(map[string]bool, len(view.Entries))
	for _, entry := range view.Entries {
		visible[entry.ID] = true
	}
	hidden := func(id string) bool { return !visible[id] }
	queries := guideQueries{view: view}
	for _, review := range book.PatchReviews {
		complete := review.Complete()
		review.CandidateIDs = slices.DeleteFunc(slices.Clone(review.CandidateIDs), hidden)
		review.ReviewedIDs = slices.DeleteFunc(slices.Clone(review.ReviewedIDs), hidden)
		if len(view.Stages) != len(book.Stages) {
			review.Title = ""
		}
		queries.reviews = append(queries.reviews, projectedReview{review, complete})
	}
	return queries
}

func (queries guideQueries) Search(query guide.Query) guide.Page {
	return queries.view.Search(query)
}

func (queries guideQueries) Related(id string, limit int) []guide.Hit {
	return queries.view.Related(id, limit)
}

func (queries guideQueries) Chapter(id string) (guide.Chapter, error) {
	for _, chapter := range queries.view.Chapters {
		if chapter.ID == id {
			return chapter, nil
		}
	}
	return guide.Chapter{}, workspace.ErrNotFound
}

func (queries guideQueries) Entry(id string) (guide.Entry, error) {
	for _, entry := range queries.view.Entries {
		if entry.ID == id {
			return entry, nil
		}
	}
	return guide.Entry{}, workspace.ErrNotFound
}

func (queries guideQueries) Build(id string) (guide.Build, error) {
	for _, build := range queries.view.Builds {
		if build.ID == id {
			return build, nil
		}
	}
	return guide.Build{}, workspace.ErrNotFound
}

type guideEncounter struct {
	Entry   guide.Entry `json:"entry"`
	Related []guide.Hit `json:"related"`
}

func (queries guideQueries) Encounter(id string) (guideEncounter, error) {
	entry, err := queries.Entry(id)
	if err != nil || entry.Kind != guide.Boss && entry.Kind != guide.Mechanic {
		return guideEncounter{}, workspace.ErrNotFound
	}
	return guideEncounter{Entry: entry, Related: queries.Related(id, guide.MaxPage)}, nil
}

type guidePatchStatus struct {
	guide.PatchID
	Title    string   `json:"title,omitempty"`
	Pending  []string `json:"pending,omitempty"`
	Reviewed []string `json:"reviewed,omitempty"`
	Total    int      `json:"total"`
	Complete bool     `json:"complete"`
}

func (queries guideQueries) PatchStatus(patch guide.PatchID, offset int) (guidePatchStatus, error) {
	for _, review := range queries.reviews {
		if review.PatchID != patch {
			continue
		}
		count := len(review.CandidateIDs)
		start := min(max(0, offset), count)
		status := guidePatchStatus{PatchID: patch, Title: review.Title, Total: count, Complete: review.complete}
		for _, id := range review.CandidateIDs[start:min(start+guide.MaxPage, count)] {
			if slices.Contains(review.ReviewedIDs, id) {
				status.Reviewed = append(status.Reviewed, id)
			} else {
				status.Pending = append(status.Pending, id)
			}
		}
		return status, nil
	}
	return guidePatchStatus{}, workspace.ErrNotFound
}

func (queries guideQueries) LatestUpdate(application *app) (guidePatchStatus, bool) {
	post := application.latestCachedOfficialNews(queries.view.AppID)
	if post == nil || post.AppID != queries.view.AppID || post.GID == "" {
		return guidePatchStatus{}, false
	}
	patch := guide.PatchID{GID: post.GID, Date: post.Date}
	if status, err := queries.PatchStatus(patch, 0); err == nil {
		return status, true
	}
	return guidePatchStatus{PatchID: patch}, true
}

func (store *GuideStore) TrackNews(caller workspace.Scope, target workspace.ObjectRef, base workspace.Revision, requestID string, post gameNewsItem, allowExcerpt bool) (workspace.ChangeSummary, bool, error) {
	if post.AppID == 0 || appIDText(post.AppID) != string(target.ID()) {
		return workspace.ChangeSummary{}, false, workspace.ErrObjectRef
	}
	news := guide.News{PatchID: guide.PatchID{GID: post.GID, Date: post.Date}, Title: post.Title, URL: post.URL}
	if allowExcerpt {
		news.Excerpt = post.Excerpt
	}
	edit := workspace.Edit[guide.News]{ExpectedRevision: base, RequestID: requestID, Operation: news}
	return commitGuide(store, caller, target, edit, func(book guide.Guide, news guide.News) (guide.Guide, string, error) {
		updated, err := book.Track(base, news, time.Now())
		return updated, "Check cached official update for affected entries", err
	})
}
