package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	workspaceReadName  = "steam_workspace_read"
	workspaceApplyName = "steam_workspace_apply"
)

var workspaceReadTool = wire.ConnectorTool{
	Name: workspaceReadName, Description: "Read a bounded, spoiler-safe projection of the current bound Steam collection or guide.",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"object_ref":{"type":"string"}},"additionalProperties":false}`),
}

var workspaceApplyTool = wire.ConnectorTool{
	Name: workspaceApplyName, Description: "Propose incremental changes to the bound Steam object for explicit approval. Never changes personal notes.",
	InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["object_ref","base_revision","operations","approval_summary"],"properties":{
		"object_ref":{"type":"string"},"base_revision":{"type":"integer","minimum":1},"approval_summary":{"type":"string","maxLength":320},
		"operations":{"type":"array","minItems":1,"maxItems":16,"items":{"type":"object","additionalProperties":false,"required":["op","entry_id","text"],
		"properties":{"op":{"type":"string","enum":["add_entry","update_entry"]},"entry_id":{"type":"string"},"text":{"type":"string","maxLength":4096}}}}}}`),
}

func workspaceAccountLabel(account string) string {
	digest := sha256.Sum256([]byte(account))
	return "Steam · " + hex.EncodeToString(digest[:8])
}

type workspaceSelector struct {
	Scope      wire.ConversationScopeID `json:"scope"`
	ObjectRef  wire.WorkspaceObjectRef  `json:"object_ref"`
	ContextRef wire.WorkspaceContextRef `json:"context_ref,omitempty"`
}

type workspaceBinding struct {
	target  workspace.ObjectRef
	focus   workspace.ObjectID
	account string
}

func (a *app) workspaceTarget(ctx context.Context, call wire.ConnectorCallParams, selector workspaceSelector, execute bool) (workspaceBinding, error) {
	if strings.TrimSpace(string(call.ConversationID)) == "" || strings.TrimSpace(string(call.OriginDeviceID)) == "" || call.Track != "main" || call.Categories == nil ||
		a.ai.active != nil && !slices.Contains(a.ai.active["connectors"], extensionID) {
		return workspaceBinding{}, workspace.ErrScope
	}
	caller, account, err := a.collectionCaller(ctx, execute)
	if err != nil || caller == workspace.PublicScope() {
		return workspaceBinding{}, workspace.ErrScope
	}
	a.initWorkspace()
	target, focus, err := a.refs.resolve(caller, selector.Scope, selector.ObjectRef, selector.ContextRef, a.clock())
	return workspaceBinding{target: target, focus: focus, account: account}, err
}

func guideEntryKey(kind, id string) string {
	key := kind + "_" + id
	if len(key) <= 64 && workspace.ObjectID(key).Valid() {
		return key
	}
	digest := sha256.Sum256([]byte(key))
	return "ref_" + hex.EncodeToString(digest[:16])
}

type workspaceView struct {
	wire.WorkspaceProjection
	focus workspace.ObjectID
}

func (view *workspaceView) add(id, text string) {
	focused := id == string(view.focus)
	if len(view.Entries) >= 8 && !focused {
		return
	}
	entry := wire.WorkspaceEntry{EntryID: wire.WorkspaceEntryID(id), Source: "object", Text: truncateRunes(text, 1024)}
	if focused {
		view.Entries = slices.Insert(view.Entries, 0, entry)
	} else {
		view.Entries = append(view.Entries, entry)
	}
}

func (a *app) workspaceRead(ctx context.Context, call wire.ConnectorCallParams) (wire.WorkspaceProjection, error) {
	var selector workspaceSelector
	if !decodeArgs(call.Args, &selector) {
		return wire.WorkspaceProjection{}, workspace.ErrScope
	}
	binding, err := a.workspaceTarget(ctx, call, selector, false)
	if err != nil {
		return wire.WorkspaceProjection{}, err
	}
	target, focus := binding.target, binding.focus
	view := workspaceView{focus: focus, WorkspaceProjection: wire.WorkspaceProjection{
		Scope: selector.Scope, ObjectRef: selector.ObjectRef, ContextRef: selector.ContextRef, Provenance: "reference",
		Attached: []wire.WorkspaceSourceLabel{"object"}, NotAttached: []wire.WorkspaceSourceLabel{"personal_notes", "friends", "global_preferences"},
	}}
	switch target.Kind() {
	case "collection":
		list, err := a.collections.read(target.Scope(), target)
		if err != nil {
			return wire.WorkspaceProjection{}, err
		}
		view.Revision = int64(list.Revision)
		view.add("summary", fmt.Sprintf("%s · %s · players: %d · games: %d · archived: %t", list.Name, list.Scenario, list.Players, len(list.Items), list.Archived))
		if err := a.projectCollectionScenario(&view, binding, list); err != nil {
			return wire.WorkspaceProjection{}, err
		}
		prefs, _ := json.Marshal(list.Preferences)
		view.add("preferences", string(prefs))
		for _, item := range list.Items {
			view.add("game_"+appIDText(item.AppID), fmt.Sprintf("%s · locked: %t · %s %s", item.State, item.Locked, item.Reason, item.RejectionReason))
		}
	case "guide":
		queries, err := a.guides.Queries(target.Scope(), target)
		if err != nil {
			return wire.WorkspaceProjection{}, err
		}
		book := queries.view
		view.Revision = int64(book.Revision)
		view.add("summary", fmt.Sprintf("%s · AppID %d · stage: %s · %d chapters, %d Wiki entries", book.GameName, book.AppID, book.CurrentStage, len(book.Chapters), len(book.Entries)))
		if err := a.projectAchievementRoute(&view, binding.account, book.AppID); err != nil {
			return wire.WorkspaceProjection{}, err
		}
		for _, chapter := range book.Chapters {
			view.add(guideEntryKey("chapter", chapter.ID), chapter.Title+"\n"+chapter.Body)
		}
		for _, entry := range book.Entries {
			view.add(guideEntryKey("wiki", entry.ID), entry.Title+"\n"+entry.Summary+"\n"+entry.Body)
		}
	default:
		return wire.WorkspaceProjection{}, workspace.ErrScope
	}
	if focus != "" && string(view.Entries[0].EntryID) != string(focus) {
		return wire.WorkspaceProjection{}, workspace.ErrContextRef
	}
	view.Entries = view.Entries[:min(8, len(view.Entries))]
	for {
		raw, err := json.Marshal(view.WorkspaceProjection)
		if err != nil || len(raw) <= 8192 {
			return view.WorkspaceProjection, err
		}
		view.Entries = view.Entries[:len(view.Entries)-1]
	}
}
