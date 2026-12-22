package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/local"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

type collectionStore struct {
	lists      *workspace.Store[collection.Collection]
	profiles   *workspace.Store[collection.GlobalPreferences]
	snapshot   *local.File[json.RawMessage]
	memoryRefs sync.Map
}

func newCollectionStore(dir string) *collectionStore {
	store := &collectionStore{
		lists:    workspace.NewStore[collection.Collection](dir, "collections"),
		profiles: workspace.NewStore[collection.GlobalPreferences](dir, "preferences"),
	}
	if dir != "" {
		store.snapshot = local.New[json.RawMessage](dir, "collections")
	}
	return store
}

func (data *steamData) collectionCaller(ctx context.Context, refresh bool) (workspace.Scope, string, error) {
	if data.setup == problemSetup && data.config.SteamID == "" {
		return workspace.PublicScope(), publicTargetScope, nil
	}
	account, issue := data.confirmedAccountID(ctx, refresh)
	if issue != "" {
		return workspace.Scope{}, "", workspace.ErrScope
	}
	scope, err := workspace.AccountScope(account)
	return scope, account, err
}

func checkCollection(caller workspace.Scope, target workspace.ObjectRef) error {
	if !workspace.SameScope(caller, target.Scope()) {
		return workspace.ErrScope
	}
	if target.Kind() != "collection" {
		return workspace.ErrObjectRef
	}
	return nil
}

func (store *collectionStore) read(caller workspace.Scope, target workspace.ObjectRef) (collection.Collection, error) {
	if err := checkCollection(caller, target); err != nil {
		return collection.Collection{}, err
	}
	current, revision, err := store.lists.Read(caller, target)
	if err != nil {
		return collection.Collection{}, err
	}
	if current.ID != target.ID() {
		return collection.Collection{}, workspace.ErrObjectRef
	}
	current.Revision = revision
	return current, nil
}

type collectionHeader struct {
	ID       workspace.ObjectID  `json:"id"`
	Name     string              `json:"name"`
	Scenario collection.Scenario `json:"scenario"`
	Players  int                 `json:"players"`
	Archived bool                `json:"archived"`
	Revision workspace.Revision  `json:"revision"`
}

func headerFor(current collection.Collection) collectionHeader {
	return collectionHeader{ID: current.ID, Name: current.Name, Scenario: current.Scenario, Players: current.Players, Archived: current.Archived, Revision: current.Revision}
}

func (store *collectionStore) list(caller workspace.Scope, page listArgs) ([]collectionHeader, error) {
	if caller == (workspace.Scope{}) {
		return nil, workspace.ErrScope
	}
	if !page.valid() {
		return nil, errors.New("invalid collection page")
	}
	var headers []collectionHeader
	var readErr error
	if store.snapshot == nil {
		store.memoryRefs.Range(func(key, _ any) bool {
			target := key.(workspace.ObjectRef)
			if workspace.SameScope(caller, target.Scope()) {
				current, err := store.read(caller, target)
				if err != nil {
					readErr = err
					return false
				}
				headers = append(headers, headerFor(current))
			}
			return true
		})
	} else {
		err := store.snapshot.View(func(entries map[string]json.RawMessage) {
			for key, raw := range entries {
				target, err := workspace.ParseObjectRef(caller, key)
				if err != nil || checkCollection(caller, target) != nil {
					continue
				}
				var record workspace.RecordEnvelope[collectionHeader]
				if json.Unmarshal(raw, &record) != nil || record.Value.ID != target.ID() || record.Revision == 0 {
					readErr = errors.New("invalid collection record")
					return
				}
				record.Value.Revision = record.Revision
				headers = append(headers, record.Value)
			}
		})
		if err != nil {
			return nil, err
		}
	}
	if readErr != nil {
		return nil, readErr
	}
	slices.SortFunc(headers, func(left, right collectionHeader) int { return cmp.Compare(left.ID, right.ID) })
	start := min(len(headers), page.Offset)
	return headers[start:min(len(headers), start+page.limit())], nil
}

func (store *collectionStore) apply(caller workspace.Scope, target workspace.ObjectRef, edit workspace.Edit[[]collection.Operation], actor collection.Authority) (workspace.ChangeSummary, bool, error) {
	if err := checkCollection(caller, target); err != nil {
		return workspace.ChangeSummary{}, false, err
	}
	result, saved, err := workspace.Commit(store.lists, caller, target, edit, func(current *collection.Collection, ops []collection.Operation) (workspace.ChangeSummary, error) {
		if edit.ExpectedRevision == 0 {
			current.ID = target.ID()
		}
		if current.ID != target.ID() {
			return workspace.ChangeSummary{}, workspace.ErrObjectRef
		}
		current.Revision = edit.ExpectedRevision
		next, summary, err := collection.Apply(*current, ops, actor, time.Now().UTC())
		if err != nil {
			return workspace.ChangeSummary{}, err
		}
		for _, member := range next.Members {
			peer, err := workspace.AccountScope(member)
			if err != nil || workspace.SameScope(caller, peer) || caller == workspace.PublicScope() {
				return workspace.ChangeSummary{}, workspace.ErrScope
			}
		}
		*current = next
		return summary, nil
	})
	if saved && store.snapshot == nil {
		store.memoryRefs.Store(target, struct{}{})
	}
	return result, saved, err
}

func (store *collectionStore) annotate(caller workspace.Scope, target workspace.ObjectRef, edit workspace.Edit[collection.PersonalEdit]) (workspace.ChangeSummary, bool, error) {
	if err := checkCollection(caller, target); err != nil {
		return workspace.ChangeSummary{}, false, err
	}
	return workspace.Commit(store.lists, caller, target, edit, func(current *collection.Collection, op collection.PersonalEdit) (workspace.ChangeSummary, error) {
		current.Revision = edit.ExpectedRevision
		next, summary, err := collection.Annotate(*current, op, time.Now().UTC())
		*current = next
		return summary, err
	})
}

func profileFor(caller workspace.Scope, target workspace.ObjectRef) (workspace.ObjectRef, error) {
	if err := checkCollection(caller, target); err != nil {
		return workspace.ObjectRef{}, err
	}
	return workspace.NewObjectRef(caller, "preferences", "global")
}

func (store *collectionStore) preferences(caller workspace.Scope, target workspace.ObjectRef) (collection.GlobalPreferences, workspace.Revision, error) {
	profile, err := profileFor(caller, target)
	if err != nil {
		return collection.GlobalPreferences{}, 0, err
	}
	prefs, revision, err := store.profiles.Read(caller, profile)
	if errors.Is(err, workspace.ErrNotFound) {
		return collection.GlobalPreferences{}, 0, nil
	}
	return prefs, revision, err
}

func (store *collectionStore) applyGlobal(caller workspace.Scope, target workspace.ObjectRef, edit workspace.Edit[collection.RuleChange], actor collection.Authority) (workspace.ChangeSummary, bool, error) {
	profile, err := profileFor(caller, target)
	if err != nil {
		return workspace.ChangeSummary{}, false, err
	}
	return workspace.Commit(store.profiles, caller, profile, edit, func(current *collection.GlobalPreferences, op collection.RuleChange) (workspace.ChangeSummary, error) {
		next, summary, err := collection.ApplyGlobal(*current, op, actor)
		*current = next
		return summary, err
	})
}
