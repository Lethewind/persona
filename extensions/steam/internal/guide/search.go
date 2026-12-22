package guide

import (
	"slices"
	"strings"
)

const MaxPage = 20

type Query struct {
	Keyword string `json:"keyword,omitempty"`
	Kind    Kind   `json:"kind,omitempty"`
	Offset  int    `json:"offset,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

type Hit struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	Summary string `json:"summary,omitempty"`
}

type Page struct {
	Total int   `json:"total"`
	Items []Hit `json:"items"`
}

func pageSize(requested int) int {
	if requested <= 0 {
		return MaxPage
	}
	return min(MaxPage, requested)
}

func (view View) Search(query Query) Page {
	needle := strings.ToLower(strings.TrimSpace(query.Keyword))
	matches := func(value string) bool { return strings.Contains(strings.ToLower(value), needle) }
	var page Page
	for _, entry := range view.Entries {
		if query.Kind != "" && entry.Kind != query.Kind {
			continue
		}
		if needle != "" && !matches(entry.Title) && !slices.ContainsFunc(entry.Aliases, matches) && !matches(entry.Summary) && !matches(entry.Body) {
			continue
		}
		if page.Total >= query.Offset && len(page.Items) < pageSize(query.Limit) {
			page.Items = append(page.Items, Hit{entry.ID, string(entry.Kind), entry.Title, entry.Summary})
		}
		page.Total++
	}
	return page
}

func (view View) Related(id string, limit int) []Hit {
	var refs []string
	for _, entry := range view.Entries {
		if entry.ID == id {
			refs = entry.RelatedIDs
			break
		}
	}
	var result []Hit
	for _, ref := range refs {
		if len(result) >= pageSize(limit) {
			break
		}
		if index := slices.IndexFunc(view.Entries, func(item Entry) bool { return item.ID == ref }); index >= 0 {
			entry := view.Entries[index]
			result = append(result, Hit{entry.ID, string(entry.Kind), entry.Title, entry.Summary})
		} else if index := slices.IndexFunc(view.Builds, func(item Build) bool { return item.ID == ref }); index >= 0 {
			build := view.Builds[index]
			result = append(result, Hit{build.ID, "build", build.Name, build.Idea})
		}
	}
	return result
}
