package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/guide"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

func TestGuideWikiQueries(t *testing.T) {
	store := NewGuideStore("")
	owner := workspace.PublicScope()
	target := createGuideFixture(t, store, owner)
	queries, err := store.Queries(owner, target)
	requireStoreOK(t, err)
	if page := queries.Search(guide.Query{Keyword: "bReEzE", Kind: guide.Mechanic}); page.Total != 1 || page.Items[0].ID != "wind" {
		t.Fatalf("alias and kind: %+v", page)
	}
	if page := queries.Search(guide.Query{Keyword: "Kraken"}); page.Total != 0 {
		t.Fatalf("locked search hit: %+v", page)
	}
	build, err := queries.Build("boat")
	if err != nil || !slices.Equal(build.Alternatives, []string{"Canoe"}) || !slices.Equal(build.EntryIDs, []string{"wind"}) {
		t.Fatalf("build: %+v, %v", build, err)
	}
	if _, err := queries.Encounter("hidden_boss"); !errors.Is(err, workspace.ErrNotFound) {
		t.Fatalf("locked boss: %v", err)
	}
	mechanic, err := queries.Encounter("wind")
	if err != nil || len(mechanic.Related) != 1 || mechanic.Related[0].ID != "boat" || mechanic.Entry.Body != "Sail east" {
		t.Fatalf("mechanic: %+v, %v", mechanic, err)
	}
	reader := guideFixture().ReaderState
	reader.SpoilerPolicy = guide.AllowNextStage
	_, _, err = store.EditPlayer(owner, target, workspace.Edit[guide.PlayerEdit]{ExpectedRevision: 1, RequestID: "advance", Operation: guide.PlayerEdit{Reader: &reader}})
	requireStoreOK(t, err)
	queries, err = store.Queries(owner, target)
	requireStoreOK(t, err)
	if boss, err := queries.Encounter("hidden_boss"); err != nil || boss.Entry.Title != "Hidden Kraken" {
		t.Fatalf("unlocked boss: %+v, %v", boss, err)
	}
}

func TestGuideCachedPatchTracking(t *testing.T) {
	store := NewGuideStore(t.TempDir())
	owner := workspace.PublicScope()
	target := createGuideFixture(t, store, owner)
	post := gameNewsItem{AppID: 99, GID: "800", Date: 123, Title: "Hidden Kraken update", Excerpt: "Breeze improved"}
	if _, _, err := store.TrackNews(owner, target, 1, "news", post, false); err == nil {
		t.Fatal("accepted a different game's post")
	}
	post.AppID = 42
	_, _, err := store.TrackNews(owner, target, 1, "news", post, false)
	requireStoreOK(t, err)
	book, _, err := store.Read(owner, target)
	if err != nil || !slices.Equal(book.PatchReviews[0].CandidateIDs, []string{"hidden_boss"}) {
		t.Fatalf("used disabled excerpt: %+v, %v", book, err)
	}
	_, _, err = store.TrackNews(owner, target, 2, "check", post, true)
	requireStoreOK(t, err)
	queries, err := store.Queries(owner, target)
	requireStoreOK(t, err)
	patch := guide.PatchID{GID: "800", Date: 123}
	status, err := queries.PatchStatus(patch, 0)
	raw, _ := json.Marshal(status)
	if err != nil || strings.Contains(strings.ToLower(string(raw)), "hidden") || !slices.Equal(status.Pending, []string{"wind"}) || status.Complete {
		t.Fatalf("patch preview: %s, %v", raw, err)
	}
	edit := workspace.Edit[guide.Patch]{RequestID: "review", ExpectedRevision: 3, Operation: guide.Patch{Review: &guide.Review{PatchID: patch, EntryIDs: []string{"wind"}}}}
	_, _, err = store.Apply(owner, target, edit)
	requireStoreOK(t, err)
	book, _, err = store.Read(owner, target)
	if err != nil || len(book.PatchReviews) != 1 || book.PatchReviews[0].Complete() || !book.UpdatedAt.IsZero() || !slices.Equal(book.PatchReviews[0].ReviewedIDs, []string{"wind"}) {
		t.Fatalf("unexpected coverage: %+v %v", book, err)
	}
	queries, err = store.Queries(owner, target)
	requireStoreOK(t, err)
	status, err = queries.PatchStatus(patch, 0)
	if err != nil || status.Complete || !slices.Equal(status.Reviewed, []string{"wind"}) {
		t.Fatalf("filtered candidates caused false completion: %+v, %v", status, err)
	}
}

func TestGuideLatestUpdateUsesCachedIdentityNotContentTime(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	now, _ := syntheticClock()
	application := &app{}
	startCacheHost(t, application, fake.http, fake.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q}`, fixtureID), now)
	store := NewGuideStore("")
	owner := workspace.PublicScope()
	target := createGuideFixture(t, store, owner)
	post := gameNewsItem{AppID: 42, GID: "800", Date: 123, Title: "Wind update"}
	cache := func() {
		application.publicData.news.Read(t.Context(), "42/true/false", newsTTL, true, func(context.Context) (*[]gameNewsItem, problem) {
			return &[]gameNewsItem{post}, ""
		})
	}
	cache()
	_, _, err := store.TrackNews(owner, target, 1, "seen", post, false)
	requireStoreOK(t, err)
	chapter := guideFixture().Chapters[0]
	chapter.Body = "New introduction"
	_, _, err = store.Apply(owner, target, workspace.Edit[guide.Patch]{ExpectedRevision: 2, RequestID: "revise", Operation: guide.Patch{Chapters: []guide.Chapter{chapter}}})
	requireStoreOK(t, err)
	queries, err := store.Queries(owner, target)
	requireStoreOK(t, err)
	if status, ok := queries.LatestUpdate(application); !ok || !slices.Equal(status.Pending, []string{"wind"}) {
		t.Fatalf("unrelated edit dismissed cached update: %+v", status)
	}
	post.GID = "801"
	cache()
	if status, ok := queries.LatestUpdate(application); !ok || status.GID != post.GID || status.Complete || status.Total != 0 || fake.hit(newsForAppPath) != 0 {
		t.Fatalf("new identity not treated as unreviewed: %+v", status)
	}
}
