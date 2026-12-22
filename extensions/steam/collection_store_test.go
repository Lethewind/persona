package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/local"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

var collectionOwner = collection.Authority{User: true, Confirmed: true}

func collectionRef(t *testing.T, id string, name workspace.ObjectID) (workspace.Scope, workspace.ObjectRef) {
	t.Helper()
	scope := workspace.PublicScope()
	if id != "" {
		var err error
		scope, err = workspace.AccountScope(id)
		if err != nil {
			t.Fatal(err)
		}
	}
	ref, err := workspace.NewObjectRef(scope, "collection", name)
	if err != nil {
		t.Fatal(err)
	}
	return scope, ref
}

func createCollection(t *testing.T, store *collectionStore, target workspace.ObjectRef, ops ...collection.Operation) workspace.Edit[[]collection.Operation] {
	t.Helper()
	create := collection.Operation{Kind: collection.Create, Name: "Friday", Scenario: collection.Coop, Players: 3}
	edit := workspace.Edit[[]collection.Operation]{RequestID: "create", Operation: append([]collection.Operation{create}, ops...)}
	if result, changed, err := store.apply(target.Scope(), target, edit, collectionOwner); err != nil || !changed || result.Revision != 1 {
		t.Fatalf("create %+v %v %v", result, changed, err)
	}
	return edit
}

func TestCollectionStoreScopesAndReceipts(t *testing.T) {
	for _, mode := range []string{"memory", "disk"} {
		t.Run(mode, func(t *testing.T) {
			dir := ""
			if mode == "disk" {
				dir = t.TempDir()
			}
			store := newCollectionStore(dir)
			owner, target := collectionRef(t, fixtureID, "a")
			other, alternate := collectionRef(t, fixtureID2, "a")
			public, anonymous := collectionRef(t, "", "a")
			if _, err := store.read(owner, target); !errors.Is(err, workspace.ErrNotFound) {
				t.Fatal(err)
			}
			if page, err := store.list(owner, listArgs{}); err != nil || len(page) != 0 {
				t.Fatal(page, err)
			}
			prefs, revision, err := store.preferences(owner, target)
			if err != nil || revision != 0 || len(prefs.Likes) != 0 {
				t.Fatal(prefs, err)
			}
			first := createCollection(t, store, target, collection.Operation{Kind: collection.Add, AppID: 42})
			createCollection(t, store, alternate)
			createCollection(t, store, anonymous)
			_, second := collectionRef(t, fixtureID, "b")
			createCollection(t, store, second)
			change := workspace.Edit[collection.RuleChange]{RequestID: "rule", Operation: collection.RuleChange{Rule: collection.Exclude, Tag: "horror"}}
			original, saved, err := store.applyGlobal(owner, target, change, collectionOwner)
			if err != nil || !saved {
				t.Fatal(original, err)
			}
			if mode == "disk" {
				for _, name := range []string{"collections.json", "preferences.json"} {
					if _, err := os.Stat(filepath.Join(dir, local.Directory, name)); err != nil {
						t.Fatal(err)
					}
				}
				store = newCollectionStore(dir)
			}
			page, err := store.list(owner, listArgs{Offset: 1, Limit: new(1)})
			if err != nil || len(page) != 1 || page[0].ID != "b" {
				t.Fatal(page, err)
			}
			if result, changed, err := store.apply(owner, target, first, collectionOwner); err != nil || changed || result.Revision != 1 {
				t.Fatal(result, err)
			}
			first.Operation[0].Name = "different"
			if _, _, err := store.apply(owner, target, first, collectionOwner); !errors.Is(err, workspace.ErrIdempotencyConflict) {
				t.Fatal(err)
			}
			if result, changed, err := store.applyGlobal(owner, second, change, collectionOwner); err != nil || changed || !reflect.DeepEqual(result, original) {
				t.Fatal(result, err)
			}
			prefs, revision, err = store.preferences(owner, second)
			if err != nil || revision != 1 || len(prefs.HardExcludes) != 1 {
				t.Fatal(prefs, err)
			}
			for _, test := range []struct {
				caller workspace.Scope
				ref    workspace.ObjectRef
			}{{other, target}, {public, target}, {owner, anonymous}, {workspace.Scope{}, anonymous}} {
				if _, err := store.read(test.caller, test.ref); !errors.Is(err, workspace.ErrScope) {
					t.Fatal(err)
				}
				if _, _, err := store.apply(test.caller, test.ref, first, collectionOwner); !errors.Is(err, workspace.ErrScope) {
					t.Fatal(err)
				}
				if _, _, err := store.preferences(test.caller, test.ref); !errors.Is(err, workspace.ErrScope) {
					t.Fatal(err)
				}
				if _, _, err := store.applyGlobal(test.caller, test.ref, change, collectionOwner); !errors.Is(err, workspace.ErrScope) {
					t.Fatal(err)
				}
			}
			if current, err := store.read(owner, target); err != nil || current.Revision != 1 || len(current.Items) != 1 {
				t.Fatal(current, err)
			}
			if prefs, revision, err := store.preferences(other, alternate); err != nil || revision != 0 || len(prefs.HardExcludes) != 0 {
				t.Fatal(prefs, err)
			}
			change.RequestID = "conflict"
			var conflict *workspace.ErrRevisionConflict
			if _, _, err := store.applyGlobal(owner, target, change, collectionOwner); !errors.As(err, &conflict) {
				t.Fatal(err)
			}
		})
	}
}

func TestCollectionStoreConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	store := newCollectionStore(dir)
	owner, target := collectionRef(t, fixtureID, "friday")
	createCollection(t, store, target)
	var group sync.WaitGroup
	var saved atomic.Int32
	for id := uint32(1); id <= 8; id++ {
		group.Go(func() {
			edit := workspace.Edit[[]collection.Operation]{RequestID: appIDText(id), ExpectedRevision: 1, Operation: []collection.Operation{{Kind: collection.Add, AppID: id}}}
			_, committed, err := newCollectionStore(dir).apply(owner, target, edit, collectionOwner)
			var conflict *workspace.ErrRevisionConflict
			if committed {
				saved.Add(1)
			} else if !errors.As(err, &conflict) {
				t.Error(err)
			}
		})
	}
	group.Wait()
	current, err := store.read(owner, target)
	if err != nil || saved.Load() != 1 || current.Revision != 2 || len(current.Items) != 1 {
		t.Fatal(current, err)
	}
}
