package guide

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

type News struct {
	PatchID
	Title   string `json:"title"`
	URL     string `json:"url,omitempty"`
	Excerpt string `json:"excerpt,omitempty"`
}

type Review struct {
	PatchID
	EntryIDs []string `json:"entry_ids"`
}

func (review PatchReview) Complete() bool {
	return len(review.CandidateIDs) != 0 && len(review.ReviewedIDs) == len(review.CandidateIDs)
}

func (book Guide) Track(expected workspace.Revision, news News, now time.Time) (Guide, error) {
	if err := workspace.CheckRevision(book.Revision, expected); err != nil {
		return Guide{}, err
	}
	book.Revision++
	book.NewsCheckedAt = now.UTC()
	book.PatchReviews = slices.Clone(book.PatchReviews)
	index := slices.IndexFunc(book.PatchReviews, func(review PatchReview) bool { return review.PatchID == news.PatchID })
	if index < 0 {
		index = len(book.PatchReviews)
		book.PatchReviews = append(book.PatchReviews, PatchReview{PatchID: news.PatchID})
	}
	review := &book.PatchReviews[index]
	review.Title = news.Title
	review.CandidateIDs = slices.Clone(review.CandidateIDs)
	content := strings.ToLower(news.Title + "\n" + news.Excerpt)
	matches := func(name string) bool {
		return strings.TrimSpace(name) != "" && strings.Contains(content, strings.ToLower(name))
	}
	links := ids{}
	for _, source := range book.Sources {
		if source.URL == news.URL {
			links[source.ID] = true
		}
	}
	for _, entry := range book.Entries {
		if matches(entry.Title) || slices.ContainsFunc(entry.Aliases, matches) || matches(entry.VerifiedVersion) ||
			slices.ContainsFunc(entry.SourceRefs, func(id string) bool { return links[id] }) {
			if !slices.Contains(review.CandidateIDs, entry.ID) {
				review.CandidateIDs = append(review.CandidateIDs, entry.ID)
			}
		}
	}
	return book, book.Validate()
}

func (book *Guide) checkEntries(check Review) error {
	index := slices.IndexFunc(book.PatchReviews, func(review PatchReview) bool { return review.PatchID == check.PatchID })
	if index < 0 || len(check.EntryIDs) == 0 {
		return errors.New("missing patch or review targets")
	}
	book.PatchReviews = slices.Clone(book.PatchReviews)
	review := &book.PatchReviews[index]
	review.ReviewedIDs = slices.Clone(review.ReviewedIDs)
	for _, id := range check.EntryIDs {
		if !slices.Contains(review.CandidateIDs, id) || slices.Contains(review.ReviewedIDs, id) {
			return errors.New("expected a pending patch candidate")
		}
		review.ReviewedIDs = append(review.ReviewedIDs, id)
	}
	return nil
}
