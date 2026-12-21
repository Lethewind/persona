package kb

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func aliasTestCanonical(id, key string, revision int64, body string) kbwire.Item {
	return kbwire.Item{
		Kind: KindDoc, ID: id, Title: "Canonical " + id,
		URL:          "https://example.feishu.cn/docx/" + id,
		CanonicalKey: key, Revision: revision, Content: body, BodyHash: "hash-" + body,
		Signals: []string{kbwire.SignalAuthored},
		Sources: []kbwire.SourceRef{{Channel: "source-b", Entry: "entry-b"}},
		Tagging: kbwire.Tagging{
			Tags:                []string{"tag-canonical"},
			SensitiveCategories: []string{"finance"},
		},
	}
}

func aliasTestStoredItem(w kbwire.Item) *Item {
	it := ItemFromWire(w)
	it.Tagging = cloneTagging(w.Tagging)
	return &it
}

func aliasTestStub(id string) *Item {
	return &Item{
		Kind: KindDoc, ID: id, Source: "source-a", Title: "Alias " + id,
		URL:   "https://example.feishu.cn/wiki/" + id,
		Where: "chat-a", Projects: []string{"project-a"}, Signals: []string{kbwire.SignalMentions},
		Aliases: []string{"alias-earlier-a"},
		Tagging: Tagging{
			Tags:                []string{"tag-alias"},
			SensitiveCategories: []string{"health"},
		},
	}
}

func aliasTestCachePresent(st *Store, kind, id string) bool {
	path := st.entityPath(kind, id)
	shard := st.itemMeta.shard(path)
	shard.mu.RLock()
	defer shard.mu.RUnlock()
	_, ok := shard.entries[path]
	return ok
}

func TestCanonicalUpdateConvergesExistingHollowAlias(t *testing.T) {
	e := testEngine(t, nil)
	st := e.Store
	const (
		stubID      = "alias-old-a"
		canonicalID = "doc-canonical-a"
	)
	stub := aliasTestStub(stubID)
	if err := st.PutItem(stub); err != nil {
		t.Fatal(err)
	}
	project := &Project{Slug: "project-a", Name: "Project A", Items: []string{KindDoc + "/" + stubID}}
	if err := st.PutProject(project); err != nil {
		t.Fatal(err)
	}

	// The canonical record first arrives without the alias, so both files exist. A later sighting carries the
	// alias and must converge the already-stored hollow record.
	first := aliasTestCanonical(canonicalID, "source_doc:canonical-a", 1, "body one")
	if _, err := e.IngestItems(context.Background(), "source-b", []kbwire.Item{first}); err != nil {
		t.Fatal(err)
	}
	// The connector wire intentionally does not carry policy-only sensitive categories; add the survivor's
	// category as the local sensitivity pipeline would have.
	if canonical, ok := st.Item(KindDoc, canonicalID); ok {
		canonical.SensitiveCategories = []string{"finance"}
		if err := st.PutItem(canonical); err != nil {
			t.Fatal(err)
		}
	}

	// Prime both metadata entries before the update that converges them; deletion and the survivor write must
	// invalidate the cache entries.
	if items := st.Items(KindDoc); len(items) != 2 {
		t.Fatalf("items before convergence = %d, want 2", len(items))
	}
	if !aliasTestCachePresent(st, KindDoc, stubID) || !aliasTestCachePresent(st, KindDoc, canonicalID) {
		t.Fatal("test setup did not populate the item metadata cache")
	}
	second := aliasTestCanonical(canonicalID, "source_doc:canonical-a", 2, "body two")
	second.Aliases = []string{stubID}
	if _, err := e.IngestItems(context.Background(), "source-b", []kbwire.Item{second}); err != nil {
		t.Fatal(err)
	}

	if _, ok := st.Item(KindDoc, stubID); ok {
		t.Fatal("hollow alias file still exists")
	}
	if aliasTestCachePresent(st, KindDoc, stubID) {
		t.Fatal("removed stub remained in the metadata cache")
	}
	if aliasTestCachePresent(st, KindDoc, canonicalID) {
		t.Fatal("survivor metadata was not invalidated after its merge write")
	}
	got, ok := st.Item(KindDoc, canonicalID)
	if !ok {
		t.Fatal("canonical survivor missing")
	}
	if got.Content != "body two" || got.CanonicalKey != "source_doc:canonical-a" {
		t.Fatalf("survivor body/key changed: %+v", got)
	}
	for _, want := range []string{stubID, "alias-earlier-a"} {
		if !slices.Contains(got.Aliases, want) {
			t.Errorf("aliases %v missing %q", got.Aliases, want)
		}
	}
	for _, want := range []string{"project-a"} {
		if !slices.Contains(got.Projects, want) {
			t.Errorf("projects %v missing %q", got.Projects, want)
		}
	}
	for _, want := range []string{"tag-canonical", "tag-alias"} {
		if !slices.Contains(got.Tags, want) {
			t.Errorf("tags %v missing %q", got.Tags, want)
		}
	}
	for _, want := range []string{"finance", "health"} {
		if !slices.Contains(got.SensitiveCategories, want) {
			t.Errorf("sensitive categories %v missing %q", got.SensitiveCategories, want)
		}
	}
	for _, want := range []string{kbwire.SignalAuthored, kbwire.SignalMentions} {
		if !slices.Contains(got.Signals, want) {
			t.Errorf("signals %v missing %q", got.Signals, want)
		}
	}
	channels := map[string]bool{}
	for _, ref := range got.Sources {
		channels[ref.Channel] = true
	}
	if !channels["source-a"] || !channels["source-b"] {
		t.Errorf("sources %+v do not include both records", got.Sources)
	}

	p, ok := st.Project("project-a")
	if !ok {
		t.Fatal("project missing")
	}
	if slices.Contains(p.Items, KindDoc+"/"+stubID) {
		t.Errorf("project still links removed stub: %v", p.Items)
	}
	if !slices.Contains(p.Items, KindDoc+"/"+canonicalID) {
		t.Errorf("project did not retarget to survivor: %v", p.Items)
	}
	if bodyless := e.BodylessItems([]string{KindDoc}, "", 10); len(bodyless) != 0 {
		t.Fatalf("bodyless items after convergence = %+v, want none", bodyless)
	}
}

func TestHollowStubFirstCanonicalArrivalFillsStub(t *testing.T) {
	e := testEngine(t, nil)
	const (
		stubID      = "alias-first-a"
		canonicalID = "doc-canonical-first-a"
	)
	stub := aliasTestStub(stubID)
	if err := e.Store.PutItem(stub); err != nil {
		t.Fatal(err)
	}
	e.Store.Items(KindDoc)
	if !aliasTestCachePresent(e.Store, KindDoc, stubID) {
		t.Fatal("test setup did not populate the stub cache")
	}
	canonical := aliasTestCanonical(canonicalID, "source_doc:canonical-first-a", 2, "canonical body")
	canonical.Aliases = []string{stubID}
	if _, err := e.IngestItems(context.Background(), "source-b", []kbwire.Item{canonical}); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.Store.Item(KindDoc, canonicalID); ok {
		t.Fatal("canonical copy was written beside the existing stub")
	}
	if aliasTestCachePresent(e.Store, KindDoc, stubID) {
		t.Fatal("filled stub metadata was not invalidated")
	}
	got, ok := e.Store.Item(KindDoc, stubID)
	if !ok || got.Content != "canonical body" || got.CanonicalKey != "source_doc:canonical-first-a" {
		t.Fatalf("stub was not filled in place: %+v (ok=%v)", got, ok)
	}
	if !slices.Contains(got.Aliases, canonicalID) || !slices.Contains(got.Tags, "tag-alias") ||
		!slices.Contains(got.Projects, "project-a") || !slices.Contains(got.SensitiveCategories, "health") {
		t.Fatalf("stub metadata was not preserved: %+v", got)
	}
	if bodyless := e.BodylessItems([]string{KindDoc}, "", 10); len(bodyless) != 0 {
		t.Fatalf("bodyless items after canonical arrival = %+v, want none", bodyless)
	}
}

func TestCanonicalFirstThenHollowAliasDoesNotCreateStub(t *testing.T) {
	t.Run("new ingestion", func(t *testing.T) {
		e := testEngine(t, nil)
		const (
			stubID      = "alias-reverse-a"
			canonicalID = "doc-canonical-reverse-a"
		)
		canonical := aliasTestCanonical(canonicalID, "source_doc:canonical-reverse-a", 3, "canonical body")
		canonical.Aliases = []string{stubID}
		storedCanonical := aliasTestStoredItem(canonical)
		storedCanonical.Source = "source-b"
		storedCanonical.Where = "owner-chat"
		storedCanonical.Note = "owner-note"
		storedCanonical.Importance = "P2"
		if err := e.Store.PutItem(storedCanonical); err != nil {
			t.Fatal(err)
		}

		incoming := kbwire.Item{
			Kind: KindDoc, ID: stubID, Title: "Late alias sighting", URL: "https://example.feishu.cn/wiki/" + stubID,
			Where: "other-chat", Note: "other-note", Summary: "other-summary",
			Projects: []string{"project-late"}, Signals: []string{kbwire.SignalMentions},
			Tagging: kbwire.Tagging{Tags: []string{"tag-late"}, Importance: "P0"}, Sensitive: true, Category: "legal_id",
			Sources: []kbwire.SourceRef{{Channel: "source-a", Entry: "entry-a"}},
		}
		if _, err := e.IngestItems(context.Background(), "source-a", []kbwire.Item{incoming}); err != nil {
			t.Fatal(err)
		}
		if _, ok := e.Store.Item(KindDoc, stubID); ok {
			t.Fatal("late hollow alias was written as a second file")
		}
		got, ok := e.Store.Item(KindDoc, canonicalID)
		if !ok {
			t.Fatal("canonical survivor missing")
		}
		if slices.Contains(got.Tags, "tag-late") || slices.Contains(got.Projects, "project-late") ||
			got.Where != "owner-chat" || got.Note != "owner-note" || got.Summary != "" || got.Importance != "P2" {
			t.Fatalf("cross-source sighting changed owner annotations: %+v", got)
		}
		if !slices.Contains(got.SensitiveCategories, "legal_id") || !slices.Contains(got.Aliases, stubID) ||
			!slices.Contains(got.Signals, kbwire.SignalMentions) ||
			!slices.ContainsFunc(got.Sources, func(ref kbwire.SourceRef) bool { return ref.Channel == "source-a" }) {
			t.Fatalf("allowed canonical fields were not unioned: %+v", got)
		}

		// The same sighting again has nothing to add: it must be skipped, not written as a new stub.
		again, err := e.IngestItems(context.Background(), "source-a", []kbwire.Item{incoming})
		if err != nil {
			t.Fatal(err)
		}
		if again.Skipped != 1 || again.Written != 0 || again.Updated != 0 {
			t.Fatalf("repeat sighting result = %+v, want one skipped item", again)
		}
		if _, ok := e.Store.Item(KindDoc, stubID); ok {
			t.Fatal("repeat sighting rebuilt the hollow alias file")
		}
	})

	t.Run("existing stub update", func(t *testing.T) {
		e := testEngine(t, nil)
		const (
			stubID      = "alias-reverse-b"
			canonicalID = "doc-canonical-reverse-b"
		)
		canonical := aliasTestCanonical(canonicalID, "source_doc:canonical-reverse-b", 3, "canonical body")
		canonical.Aliases = []string{stubID}
		if err := e.Store.PutItem(aliasTestStoredItem(canonical)); err != nil {
			t.Fatal(err)
		}
		stub := aliasTestStub(stubID)
		if err := e.Store.PutItem(stub); err != nil {
			t.Fatal(err)
		}
		if _, err := e.IngestItems(context.Background(), "source-a", []kbwire.Item{kbwire.Item{
			Kind: KindDoc, ID: stubID, Title: stub.Title, URL: stub.URL,
		}}); err != nil {
			t.Fatal(err)
		}
		if _, ok := e.Store.Item(KindDoc, stubID); ok {
			t.Fatal("existing hollow alias survived its update")
		}
		if _, ok := e.Store.Item(KindDoc, canonicalID); !ok {
			t.Fatal("canonical survivor missing")
		}
	})
}

func TestAliasDedupNeverRemovesBodyOrDifferentCanonicalKey(t *testing.T) {
	e := testEngine(t, nil)
	const canonicalID = "doc-canonical-safe-a"
	canonical := aliasTestCanonical(canonicalID, "source_doc:canonical-safe-a", 4, "canonical body")
	canonical.Aliases = []string{"alias-with-body-a", "alias-other-key-a"}
	if err := e.Store.PutItem(aliasTestStoredItem(canonical)); err != nil {
		t.Fatal(err)
	}
	withBody := aliasTestStub("alias-with-body-a")
	withBody.Content = "independent non-empty body"
	withBody.BodyHash = "hash-independent"
	if err := e.Store.PutItem(withBody); err != nil {
		t.Fatal(err)
	}
	otherKey := aliasTestStub("alias-other-key-a")
	otherKey.CanonicalKey = "source_doc:different-entity-a"
	if err := e.Store.PutItem(otherKey); err != nil {
		t.Fatal(err)
	}

	removed, err := e.ReconcileItemAliases()
	if err != nil {
		t.Fatal(err)
	}
	if removed != 0 {
		t.Fatalf("removed %d protected records, want 0", removed)
	}
	if _, err := e.IngestItems(context.Background(), "source-b", []kbwire.Item{
		aliasTestCanonical(canonicalID, "source_doc:canonical-safe-a", 4, "canonical body"),
	}); err != nil {
		t.Fatal(err)
	}
	if got, ok := e.Store.Item(KindDoc, "alias-with-body-a"); !ok || got.Content != "independent non-empty body" {
		t.Fatalf("body-bearing duplicate was touched: %+v (ok=%v)", got, ok)
	}
	if got, ok := e.Store.Item(KindDoc, "alias-other-key-a"); !ok || got.CanonicalKey != "source_doc:different-entity-a" {
		t.Fatalf("different canonical key was touched: %+v (ok=%v)", got, ok)
	}
}

func TestLinkStubAfterCanonicalMergeDoesNotRecreateHollowAlias(t *testing.T) {
	e := testEngine(t, nil)
	const (
		aliasID     = "abcdefghijklmnopqrstuvwxyz1"
		canonicalID = "docCanonicalMessageA"
	)
	canonical := aliasTestCanonical(canonicalID, "source_doc:canonicalMessageA", 2, "canonical body")
	canonical.Aliases = []string{aliasID}
	if err := e.Store.PutItem(aliasTestStoredItem(canonical)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Ingest(context.Background(), named("feed"), SourceChat{ID: "chat-a", Name: "Example Chat"}, []SourceMessage{
		{ID: "message-a", SenderName: "Example Sender", Text: "notes https://example.feishu.cn/wiki/" + aliasID, At: time.Now().Add(-time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.Store.Item(KindDoc, aliasID); ok {
		t.Fatal("archived link recreated the hollow alias file")
	}
	got, ok := e.Store.Item(KindDoc, canonicalID)
	if !ok {
		t.Fatal("canonical survivor missing")
	}
	if !slices.ContainsFunc(got.Sources, func(ref kbwire.SourceRef) bool { return ref.Channel == "feed" }) {
		t.Fatalf("link sighting source was not merged: %+v", got.Sources)
	}
	for _, id := range []string{"message-warm", "message-quiet"} {
		if _, err := e.Ingest(context.Background(), named("feed"), SourceChat{ID: "chat-a", Name: "Example Chat"}, []SourceMessage{
			{ID: id, SenderName: "Example Sender", Text: "notes https://example.feishu.cn/wiki/" + aliasID, At: time.Now().Add(-time.Hour)},
		}); err != nil {
			t.Fatal(err)
		}
		if id == "message-warm" {
			reads := e.Store.itemMeta.reads.Load()
			if _, err := e.Ingest(context.Background(), named("feed"), SourceChat{ID: "chat-a", Name: "Example Chat"}, []SourceMessage{
				{ID: "message-quiet-2", SenderName: "Example Sender", Text: "notes https://example.feishu.cn/wiki/" + aliasID, At: time.Now().Add(-time.Hour)},
			}); err != nil {
				t.Fatal(err)
			}
			if after := e.Store.itemMeta.reads.Load(); after != reads {
				t.Fatalf("unchanged repeat link performed %d metadata file open(s)", after-reads)
			}
		}
	}
}

func TestAliasDedupHashOnlyEmptyContentIsStillHollow(t *testing.T) {
	e := testEngine(t, nil)
	const (
		stubID      = "alias-hash-only-a"
		canonicalID = "doc-canonical-hash-only-a"
	)
	canonical := aliasTestCanonical(canonicalID, "source_doc:canonical-hash-only-a", 2, "canonical body")
	canonical.Aliases = []string{stubID}
	if err := e.Store.PutItem(aliasTestStoredItem(canonical)); err != nil {
		t.Fatal(err)
	}
	stub := aliasTestStub(stubID)
	stub.BodyHash = "stale-fetch-hash"
	stub.BodyState = kbwire.BodyPendingSync
	stub.Note = "unreadable: permission denied"
	if err := e.Store.PutItem(stub); err != nil {
		t.Fatal(err)
	}
	removed, err := e.ReconcileItemAliases()
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed %d hash-only shell, want 1", removed)
	}
	if _, ok := e.Store.Item(KindDoc, stubID); ok {
		t.Fatal("hash-only empty shell remained")
	}
	if got, ok := e.Store.Item(KindDoc, canonicalID); !ok || got.Note != "" {
		t.Fatalf("unreadable stub note was copied over the canonical item: %+v", got)
	}
}

func TestPruneReconcilesStockHollowAliases(t *testing.T) {
	e := testEngine(t, nil)
	const (
		stubID      = "alias-stock-a"
		canonicalID = "doc-canonical-stock-a"
	)
	canonical := aliasTestCanonical(canonicalID, "source_doc:canonical-stock-a", 2, "stock body")
	canonical.Aliases = []string{stubID}
	if err := e.Store.PutItem(aliasTestStoredItem(canonical)); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutItem(aliasTestStub(stubID)); err != nil {
		t.Fatal(err)
	}
	if n := e.Prune(time.Now().UTC()); n == 0 {
		t.Fatal("Prune did not report the reconciled alias")
	}
	if _, ok := e.Store.Item(KindDoc, stubID); ok {
		t.Fatal("stock hollow alias remained after Prune")
	}
}

func TestHollowAliasMergePreservesProtectedMetadata(t *testing.T) {
	e := testEngine(t, nil)
	const (
		stubID      = "alias-protected-a"
		canonicalID = "doc-canonical-protected-a"
	)
	canonical := aliasTestCanonical(canonicalID, "source_doc:canonical-protected-a", 2, "canonical body")
	canonical.Aliases = []string{stubID}
	survivor := aliasTestStoredItem(canonical)
	survivor.Locked = true
	survivor.Importance = "P2"
	survivor.Relevance = 40
	survivor.LockedFields = []string{"tags", "projects", "note"}
	survivor.Provenance = map[string]Provenance{"note": {By: "ext-c"}}
	survivor.Excluded = map[string][]string{"projects": {"project-excluded-c"}}
	if err := e.Store.PutItem(survivor); err != nil {
		t.Fatal(err)
	}
	stub := aliasTestStub(stubID)
	stub.Pinned = "confirmed-fact-h"
	stub.Locked = true
	stub.Importance = "P0"
	stub.Relevance = 95
	stub.LockedFields = []string{"summary"}
	stub.Provenance = map[string]Provenance{"summary": {By: "ext-h"}}
	stub.Excluded = map[string][]string{"projects": {"project-excluded-h"}}
	if err := e.Store.PutItem(stub); err != nil {
		t.Fatal(err)
	}
	project := &Project{Slug: "project-a", Name: "Project A", Items: []string{KindDoc + "/" + stubID}}
	if err := e.Store.PutProject(project); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ReconcileItemAliases(); err != nil {
		t.Fatal(err)
	}
	got, ok := e.Store.Item(KindDoc, canonicalID)
	if !ok {
		t.Fatal("survivor missing")
	}
	if got.Pinned != "confirmed-fact-h" || !got.Locked || got.Importance != "P0" || got.Relevance != 95 {
		t.Fatalf("protected scalar metadata was lost: %+v", got.Tagging)
	}
	for _, want := range []string{"tags", "projects", "note", "summary"} {
		if !slices.Contains(got.LockedFields, want) {
			t.Errorf("locked fields %v missing %q", got.LockedFields, want)
		}
	}
	for _, field := range []string{"note", "summary"} {
		if _, ok := got.Provenance[field]; !ok {
			t.Errorf("provenance %v missing %q", got.Provenance, field)
		}
	}
	for _, want := range []string{"project-excluded-c", "project-excluded-h"} {
		if !slices.Contains(got.Excluded["projects"], want) {
			t.Errorf("item exclusions %v missing %q", got.Excluded["projects"], want)
		}
	}
	for _, want := range []string{"tag-canonical", "tag-alias", "project-a"} {
		if want == "tag-canonical" && !slices.Contains(got.Tags, want) {
			t.Errorf("tags %v missing %q", got.Tags, want)
		}
		if want == "tag-alias" && !slices.Contains(got.Tags, want) {
			t.Errorf("tags %v missing %q", got.Tags, want)
		}
		if want == "project-a" && !slices.Contains(got.Projects, want) {
			t.Errorf("projects %v missing %q", got.Projects, want)
		}
	}
}

func TestHollowAliasMergeDeletesKeysEmptiedByExclusions(t *testing.T) {
	e := testEngine(t, nil)
	const (
		stubID      = "alias-empty-links-a"
		canonicalID = "doc-canonical-empty-links-a"
	)
	canonical := aliasTestCanonical(canonicalID, "source_doc:canonical-empty-links-a", 2, "canonical body")
	canonical.Aliases = []string{stubID}
	survivor := aliasTestStoredItem(canonical)
	survivor.Projects = []string{"project-a"}
	survivor.Sensitive = true
	survivor.Category = "health"
	survivor.SensitiveCategories = []string{"health"}
	if err := e.Store.PutItem(survivor); err != nil {
		t.Fatal(err)
	}
	stub := aliasTestStub(stubID)
	stub.Projects = []string{"project-a"}
	stub.Excluded = map[string][]string{"projects": {"project-a"}}
	stub.SensitiveCategories = []string{"finance"}
	if err := e.Store.PutItem(stub); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ReconcileItemAliases(); err != nil {
		t.Fatal(err)
	}
	path := e.Store.entityPath(KindDoc, canonicalID)
	var raw map[string]json.RawMessage
	if ok, err := readJSON(path, &raw); err != nil || !ok {
		t.Fatalf("read survivor: ok=%v err=%v", ok, err)
	}
	if _, exists := raw["projects"]; exists {
		t.Fatalf("projects key remained after the exclusion emptied the list: %s", raw["projects"])
	}
	if _, exists := raw["category"]; exists {
		t.Fatalf("single category key remained after multiple sensitive categories: %s", raw["category"])
	}
	got, ok := e.Store.Item(KindDoc, canonicalID)
	if !ok || len(got.Projects) != 0 || !slices.Contains(got.SensitiveCategories, "health") ||
		!slices.Contains(got.SensitiveCategories, "finance") {
		t.Fatalf("unexpected survivor after empty-list overlay: %+v", got)
	}
}

func TestHollowAliasMergeMovesProjectExclusionBeforeRelink(t *testing.T) {
	e := testEngine(t, nil)
	const (
		stubID      = "alias-excluded-a"
		canonicalID = "doc-canonical-excluded-a"
		projectSlug = "project-a"
	)
	canonical := aliasTestCanonical(canonicalID, "source_doc:canonical-excluded-a", 2, "canonical body")
	canonical.Aliases = []string{stubID}
	if err := e.Store.PutItem(aliasTestStoredItem(canonical)); err != nil {
		t.Fatal(err)
	}
	stub := aliasTestStub(stubID)
	if err := e.Store.PutItem(stub); err != nil {
		t.Fatal(err)
	}
	fromKey := KindDoc + "/" + stubID
	toKey := KindDoc + "/" + canonicalID
	project := &Project{
		Slug: projectSlug, Name: "Project A", Items: []string{fromKey},
		Tagging: Tagging{Excluded: map[string][]string{"items": {fromKey}}},
	}
	if err := e.Store.PutProject(project); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ReconcileItemAliases(); err != nil {
		t.Fatal(err)
	}
	got, ok := e.Store.Project(projectSlug)
	if !ok {
		t.Fatal("project missing")
	}
	if slices.Contains(got.Items, fromKey) || slices.Contains(got.Items, toKey) {
		t.Fatalf("excluded document was re-added to project items: %v", got.Items)
	}
	if slices.Contains(got.Excluded["items"], fromKey) || !slices.Contains(got.Excluded["items"], toKey) {
		t.Fatalf("project exclusion was not migrated: %v", got.Excluded["items"])
	}
}

func TestCanonicalAliasInvalidationDoesNotWaitForRebuild(t *testing.T) {
	e := testEngine(t, nil)
	st := e.Store
	const canonicalID = "doc-index-a"
	canonical := aliasTestCanonical(canonicalID, "source_doc:canonical-index-a", 1, "body")
	canonical.Aliases = []string{"aliasIndexA"}
	if err := st.PutItem(aliasTestStoredItem(canonical)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		if err := st.PutItem(&Item{Kind: KindDoc, ID: fmt.Sprintf("doc-index-%02d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	st.itemMetaReadDone = func() {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
	}
	rebuilt := make(chan struct{})
	go func() {
		st.canonicalAliasTargets(KindDoc)
		close(rebuilt)
	}()
	<-started
	invalidated := make(chan struct{})
	go func() {
		st.invalidateItemAliases(KindDoc)
		close(invalidated)
	}()
	select {
	case <-invalidated:
	case <-time.After(2 * time.Second):
		t.Fatal("alias invalidation blocked behind a full index rebuild")
	}
	unblock()
	<-rebuilt
	st.itemMetaReadDone = nil

	if got, ok := st.canonicalItemByName(KindDoc, "aliasIndexA"); !ok || got.ID != canonicalID {
		t.Fatalf("canonical alias lookup after rebuild = %+v, %v", got, ok)
	}
	reads := st.itemMeta.reads.Load()
	if _, ok := st.canonicalItemByName(KindDoc, "aliasIndexA"); !ok {
		t.Fatal("cached canonical alias lookup failed")
	}
	if after := st.itemMeta.reads.Load(); after != reads {
		t.Fatalf("cached alias lookup opened %d more item file(s)", after-reads)
	}
}

func TestAliasDedupConcurrentReadWriteRace(t *testing.T) {
	e := testEngine(t, nil)
	const (
		stubID      = "alias-concurrent-a"
		canonicalID = "doc-canonical-concurrent-a"
	)
	canonical := aliasTestCanonical(canonicalID, "source_doc:canonical-concurrent-a", 5, "concurrent body")
	canonical.Aliases = []string{stubID}
	if err := e.Store.PutItem(aliasTestStoredItem(canonical)); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutItem(aliasTestStub(stubID)); err != nil {
		t.Fatal(err)
	}
	e.Store.Items(KindDoc) // prime the metadata cache before concurrent readers

	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for writer := 0; writer < 4; writer++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				item := aliasTestCanonical(canonicalID, "source_doc:canonical-concurrent-a", 5, "concurrent body")
				item.Sources = []kbwire.SourceRef{{Channel: "source-b", Binding: fmt.Sprintf("binding-%d", i), Entry: "entry-b"}}
				if _, err := e.IngestItems(ctx, "source-b", []kbwire.Item{item}); err != nil {
					errs <- err
					return
				}
			}
		}(writer)
	}
	for reader := 0; reader < 4; reader++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if _, err := e.Store.ItemsContext(ctx, KindDoc); err != nil {
					errs <- err
					return
				}
				if _, err := e.ListContext(ctx, KindDoc, "", true); err != nil {
					errs <- err
					return
				}
				_ = e.BodylessItems([]string{KindDoc}, "", 10)
			}
		}()
	}
	for reconciler := 0; reconciler < 2; reconciler++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				if _, err := e.ReconcileItemAliases(); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if _, ok := e.Store.Item(KindDoc, stubID); ok {
		t.Fatal("hollow alias survived concurrent reconciliation")
	}
}
