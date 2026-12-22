package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/local"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
	"github.com/nwverse/persona/sdk/go/wire"
)

const workspaceFocusTTL = 24 * time.Hour

func (a *app) initWorkspace() {
	a.workspaceOnce.Do(func() {
		a.refs = newWorkspaceRefs(a.dataDir)
		a.collections = newCollectionStore(a.dataDir)
		a.guides = NewGuideStore(a.dataDir)
		notify := func() {
			if a.work.notify != nil {
				_ = a.work.notify(extensionID)
			}
		}
		a.collections.lists.AfterCommit = notify
		a.collections.profiles.AfterCommit = notify
		a.guides.records.AfterCommit = notify
	})
}

type workspaceReference struct {
	Target string             `json:"target"`
	Focus  workspace.ObjectID `json:"focus,omitempty"`
	Issued time.Time          `json:"issued,omitzero"`
}

type workspaceRefs struct {
	file      *local.File[workspaceReference]
	proposals *local.File[workspaceProposal]
}

func newWorkspaceRefs(dir string) workspaceRefs {
	return workspaceRefs{file: local.New[workspaceReference](dir, "workspace-refs"), proposals: local.New[workspaceProposal](dir, "workspace-proposals")}
}

func (refs workspaceRefs) issue(target workspace.ObjectRef, focus workspace.ObjectID, now time.Time) (wire.ConversationIntent, error) {
	if _, err := workspace.NewContextRef(target, focus, now, workspaceFocusTTL); err != nil {
		return wire.ConversationIntent{}, err
	}
	digest := sha256.Sum256([]byte(target.String()))
	object := "obj_" + hex.EncodeToString(digest[:])
	var nonce [16]byte
	rand.Read(nonce[:])
	contextID := "ctx_" + hex.EncodeToString(nonce[:])
	err := refs.file.Update(func(entries map[string]workspaceReference) (bool, error) {
		if _, exists := entries[contextID]; exists {
			return false, workspace.ErrContextRef
		}
		maps.DeleteFunc(entries, func(_ string, ref workspaceReference) bool {
			return !ref.Issued.IsZero() && now.Sub(ref.Issued) >= workspaceFocusTTL
		})
		entries[object] = workspaceReference{Target: target.String()}
		entries[contextID] = workspaceReference{Target: target.String(), Focus: focus, Issued: now}
		return true, nil
	})
	if err != nil {
		return wire.ConversationIntent{}, err
	}
	return wire.ConversationIntent{Scope: wire.ConversationScopeID(target.Kind()), ObjectRef: wire.WorkspaceObjectRef(object), ContextRef: wire.WorkspaceContextRef(contextID)}, nil
}

func (refs workspaceRefs) resolve(caller workspace.Scope, scope wire.ConversationScopeID, object wire.WorkspaceObjectRef, contextID wire.WorkspaceContextRef, now time.Time) (workspace.ObjectRef, workspace.ObjectID, error) {
	var binding, interaction workspaceReference
	if err := refs.file.View(func(entries map[string]workspaceReference) {
		binding, interaction = entries[string(object)], entries[string(contextID)]
	}); err != nil {
		return workspace.ObjectRef{}, "", err
	}
	target, err := workspace.ParseObjectRef(caller, binding.Target)
	if err != nil || !binding.Issued.IsZero() || !workspace.SameScope(target.Scope(), caller) || string(target.Kind()) != string(scope) {
		return workspace.ObjectRef{}, "", workspace.ErrScope
	}
	if contextID == "" {
		return target, "", nil
	}
	if binding.Target != interaction.Target {
		return workspace.ObjectRef{}, "", workspace.ErrContextRef
	}
	ref, err := workspace.NewContextRef(target, interaction.Focus, interaction.Issued, workspaceFocusTTL)
	if err != nil {
		return workspace.ObjectRef{}, "", err
	}
	focus, err := ref.Resolve(caller, target, now)
	return target, focus, err
}
