package main

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWorkspaceConcurrentFocusAndReopen(t *testing.T) {
	dir, now := t.TempDir(), time.Now()
	owner, first := collectionRef(t, fixtureID, "first")
	_, second := collectionRef(t, fixtureID, "second")
	targets := []workspace.ObjectRef{first, second, first}
	focuses := []workspace.ObjectID{"game_1", "game_2", "game_3"}
	intents := make([]wire.ConversationIntent, len(targets))
	var group sync.WaitGroup
	for index, target := range targets {
		group.Go(func() {
			var err error
			intents[index], err = newWorkspaceRefs(dir).issue(target, focuses[index], now)
			if err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	refs := newWorkspaceRefs(dir)
	for index, intent := range intents {
		if err := wire.Validate("ConversationIntent", intent); err != nil {
			t.Fatal(err)
		}
		target, focus, err := refs.resolve(owner, intent.Scope, intent.ObjectRef, intent.ContextRef, now)
		if err != nil || target != targets[index] || focus != focuses[index] {
			t.Fatalf("crossed devices: %v %s %v", target, focus, err)
		}
	}
	if intents[0].ObjectRef != intents[2].ObjectRef || intents[0].ContextRef == intents[2].ContextRef {
		t.Fatal("a new focus must not replace the object or the previous focus")
	}
	intent := intents[0]
	for _, invalid := range []struct {
		caller workspace.Scope
		scope  wire.ConversationScopeID
		focus  wire.WorkspaceContextRef
		at     time.Time
	}{
		{workspace.PublicScope(), intent.Scope, intent.ContextRef, now},
		{owner, "guide", intent.ContextRef, now},
		{owner, intent.Scope, intents[1].ContextRef, now},
		{owner, intent.Scope, intent.ContextRef, now.Add(workspaceFocusTTL)},
	} {
		if _, _, err := refs.resolve(invalid.caller, invalid.scope, intent.ObjectRef, invalid.focus, invalid.at); err == nil {
			t.Fatal("accepted mismatched or expired focus")
		}
	}
	if target, _, err := refs.resolve(owner, intent.Scope, intent.ObjectRef, "", now.Add(48*time.Hour)); err != nil || target != first {
		t.Fatal("stable binding expired with focus", err)
	}
}

func TestWorkspaceInvalidateOnlyAfterCommit(t *testing.T) {
	application := &app{dataDir: t.TempDir()}
	owner, target := collectionRef(t, fixtureID, "batch")
	var notifications int
	application.work.notify = func(id string) error {
		notifications++
		if _, err := newCollectionStore(application.dataDir).read(owner, target); err != nil || id != extensionID {
			t.Fatalf("not a post-commit notification: %q, %v", id, err)
		}
		return errors.New("disconnected")
	}
	store := application.collectionStore()
	edit := createCollection(t, store, target, collection.Operation{Kind: collection.Add, AppID: 42})
	if _, committed, err := store.apply(owner, target, edit, collectionOwner); err != nil || committed || notifications != 1 {
		t.Fatalf("batch or replay: %v %v, %d notifications", committed, err, notifications)
	}
	edit.RequestID = "stale"
	if _, _, err := store.apply(owner, target, edit, collectionOwner); err == nil || notifications != 1 {
		t.Fatal("notified for rejected commit")
	}
	_, _, err := store.applyGlobal(owner, target, workspace.Edit[collection.RuleChange]{RequestID: "prefs", Operation: collection.RuleChange{Rule: collection.Like, Tag: "RPG"}}, collectionOwner)
	requireStoreOK(t, err)
	createGuideFixture(t, application.guideStore(), owner)
	if notifications != 3 {
		t.Fatalf("got %d notifications for three commits", notifications)
	}
}
