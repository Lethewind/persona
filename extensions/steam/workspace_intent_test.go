package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWorkspaceIntentsAndComposeFallback(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	application := &app{}
	host := startCacheHost(t, application, fake.http, fake.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q}`, fixtureID), time.Now)
	owner, target := collectionRef(t, fixtureID, "weekend")
	createCollection(t, application.collections, target, collection.Operation{Kind: collection.Add, AppID: 42})
	seedRichGuide(t, application, 42)
	var doc wire.Manifest
	requireStoreOK(t, json.Unmarshal(manifest, &doc))
	seen := make(map[string]wire.ConversationIntent)
	for _, test := range []struct {
		state                              pageState
		action, prompt, text, scope, focus string
	}{
		{pageState{Collections: true, CollectionView: colViewDetail, CollectionID: "weekend", CollectionState: colStateAll}, "collection-collaborate", "steam-collection-discuss", collectionDiscussText, "collection", "summary"},
		{pageState{Collections: true, CollectionView: colViewItem, CollectionID: "weekend", CollectionItemAppID: 42, CollectionState: colStateAll}, "collection-collaborate", "steam-collection-discuss", collectionDiscussText, "collection", "game_42"},
		{pageState{GuideAppID: 42, GuideChapterID: "chap-act1-boss"}, "guide-collaborate", "steam-guide-discuss", guideDiscussText, "guide", "chapter_chap-act1-boss"},
		{pageState{GuideAppID: 42, GuideEntryID: "mech_vulnerable"}, "guide-collaborate", "steam-guide-discuss", guideDiscussText, "guide", "wiki_mech_vulnerable"},
	} {
		nav := dslNav(15, "en")
		nav.State = ext.EncodeState(test.state)
		view := collectionRenderView(t, application, nav)
		if !hasAction(view, test.action) {
			t.Fatalf("missing collaboration action for %s", test.focus)
		}
		for _, presentation := range []wire.WorkspacePresentation{"panel", "sheet", "page", "future", ""} {
			nav.ConversationPresentations = nil
			if presentation != "" {
				nav.ConversationPresentations = []wire.WorkspacePresentation{presentation}
			}
			result := actionResult(t, host, nav, view, test.action, nil)
			if !presentation.Valid() {
				if result.Conversation != nil || result.OpenURL != topicComposeURL(test.prompt, test.text) {
					t.Fatalf("unsafe fallback: %+v", result)
				}
				continue
			}
			intent := result.Conversation
			if intent == nil || intent.Presentation != presentation || string(intent.Scope) != test.scope || string(intent.PromptID) != test.prompt || result.Push != nil || result.Pop || result.OpenURL != "" {
				t.Fatalf("unexpected navigation: %+v", result)
			}
			if !slices.ContainsFunc(doc.ConversationScopes, func(scope wire.ConversationScope) bool {
				return scope.ID == intent.Scope && slices.Contains(scope.UI, extensionID) && slices.Contains(scope.Prompts, intent.PromptID) && slices.Equal(scope.Operations, wire.WorkspaceOperations)
			}) {
				t.Fatalf("undeclared intent %+v", intent)
			}
			resolved, _, err := application.refs.resolve(owner, intent.Scope, intent.ObjectRef, intent.ContextRef, time.Now())
			if err != nil || resolved.Scope() != owner {
				t.Fatal("invalid owner", err)
			}
			if previous, exists := seen[test.scope]; exists && (previous.ObjectRef != intent.ObjectRef || previous.ContextRef == intent.ContextRef) {
				t.Fatal("reopening changed binding or recycled focus")
			}
			seen[test.scope] = *intent
			if got := workspaceProjectionFor(t, application, *intent); string(got.Entries[0].EntryID) != test.focus {
				t.Fatalf("wrong focus: %+v", got)
			}
		}
	}
	if active, err := application.stores.topics.Context(); err != nil || active != nil {
		t.Fatalf("workspace touched the old topic slot: %+v %v", active, err)
	}
}
