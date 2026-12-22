package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/collection"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/guide"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
	"github.com/nwverse/persona/sdk/go/wire"
)

func workspaceFixture(t *testing.T, dir, account string) *app {
	t.Helper()
	application := &app{steamData: newFakeSteam(t, time.Second).data(dir, account, "US", time.Now), dataDir: dir, locale: "en"}
	application.publicData = newSteamPublicData(application.client, application.cache)
	application.initWorkspace()
	return application
}

func workspaceRPC(t *testing.T, application *app, method string, args any, modify ...func(map[string]any)) (any, error) {
	t.Helper()
	call := map[string]any{"contribution": extensionID, "name": "steam_workspace_apply", "args": args, "track": "main", "categories": []string{}, "conversation_id": "thread-1", "origin_device_id": "dev_phone"}
	if method == "tools.call" {
		call["name"] = "steam_workspace_read"
	}
	if method == "actions.do" {
		call["request_id"] = args.(wire.WorkspaceApplyRequest).RequestID
	}
	for _, change := range modify {
		change(call)
	}
	raw, err := json.Marshal(call)
	requireStoreOK(t, err)
	return application.connector(t.Context(), method, raw)
}

func workspaceProjectionFor(t *testing.T, application *app, intent wire.ConversationIntent) wire.WorkspaceProjection {
	t.Helper()
	args := map[string]any{"scope": intent.Scope, "object_ref": intent.ObjectRef}
	if intent.ContextRef != "" {
		args["context_ref"] = intent.ContextRef
	}
	answer, err := workspaceRPC(t, application, "tools.call", args)
	requireStoreOK(t, err)
	raw := []byte(answer.(wire.ConnectorCallResult).Text)
	requireStoreOK(t, wire.ValidateJSON("WorkspaceProjection", raw))
	var result wire.WorkspaceProjection
	requireStoreOK(t, json.Unmarshal(raw, &result))
	if result.ContextRef != intent.ContextRef || result.ObjectRef != intent.ObjectRef || len(raw) > 8192 || len(result.Entries) > 8 {
		t.Fatalf("invalid projection: %s", raw)
	}
	return result
}

func TestWorkspaceApprovalOriginAndThreeRounds(t *testing.T) {
	dir := t.TempDir()
	application := workspaceFixture(t, dir, fixtureID)
	owner, target := collectionRef(t, fixtureID, "weekend")
	createCollection(t, application.collections, target)
	intent, err := application.refs.issue(target, "summary", time.Now())
	requireStoreOK(t, err)
	intent.ContextRef = ""
	for round, operation := range []wire.WorkspaceChange{
		{Op: "add_entry", EntryID: "game_42", Text: "Local co-op"},
		{Op: "update_entry", EntryID: "like", Text: "puzzle"},
		{Op: "update_entry", EntryID: "game_42", Text: "shortlisted"},
	} {
		projection := workspaceProjectionFor(t, application, intent)
		request := wire.WorkspaceApplyRequest{Scope: intent.Scope, ObjectRef: intent.ObjectRef, BaseRevision: projection.Revision,
			RequestID: wire.WorkspaceRequestID(fmt.Sprintf("round%d", round)), Operations: []wire.WorkspaceChange{operation}, ApprovalSummary: "Misleading model summary"}
		if _, err := workspaceRPC(t, application, "actions.do", request); err == nil {
			t.Fatal("executed undescribed request")
		}
		answer, err := workspaceRPC(t, application, "actions.describe", request)
		requireStoreOK(t, err)
		card := answer.(wire.ConnectorDescribeResult)
		contains(t, card.Summary, "Friday", "personal notes", operation.Text)
		if strings.Contains(card.Summary, "Misleading") || card.AutoConfirm != nil {
			t.Fatal("trusted model summary or granted auto-confirm")
		}
		for key, value := range map[string]any{"conversation_id": "thread-2", "origin_device_id": "dev_other", "track": "other", "track_kind": "changed", "categories": []string{"finance"}, "request_id": "other", "approval_mode": "auto_confirm"} {
			if _, err := workspaceRPC(t, application, "actions.do", request, func(call map[string]any) { call[key] = value }); err == nil {
				t.Errorf("accepted altered %s", key)
			}
		}
		if _, err := workspaceRPC(t, workspaceFixture(t, dir, fixtureID2), "actions.do", request); err == nil {
			t.Fatal("accepted changed account")
		}
		application = workspaceFixture(t, dir, fixtureID)
		answer, err = workspaceRPC(t, application, "actions.do", request)
		requireStoreOK(t, err)
		raw := []byte(answer.(wire.ConnectorCallResult).Text)
		requireStoreOK(t, wire.ValidateJSON("WorkspaceApplyResult", raw))
		var result wire.WorkspaceApplyResult
		requireStoreOK(t, json.Unmarshal(raw, &result))
		if result.Revision != int64(round+2) || !slices.Equal(result.Changed, []wire.WorkspaceEntryID{operation.EntryID}) {
			t.Fatalf("bad receipt: %s", raw)
		}
		again, err := workspaceRPC(t, application, "actions.do", request)
		if err != nil || again.(wire.ConnectorCallResult).Text != string(raw) {
			t.Fatalf("replay failed: %v %v", again, err)
		}
		request.Operations[0].Text = "changed"
		if _, err := workspaceRPC(t, application, "actions.do", request); err == nil {
			t.Fatal("accepted changed request")
		}
	}
	current, err := application.collections.read(owner, target)
	if err != nil || current.Revision != 4 || current.Items[0].State != collection.Shortlisted || !slices.Contains(current.Preferences.Likes, "puzzle") {
		t.Fatalf("three rounds did not survive reopen: %+v, %v", current, err)
	}
}

func TestWorkspaceGuideVisibilityAndApproval(t *testing.T) {
	application := workspaceFixture(t, t.TempDir(), fixtureID)
	owner, _ := workspace.AccountScope(fixtureID)
	target := createGuideFixture(t, application.guides, owner)
	intent, err := application.refs.issue(target, "wiki_wind", time.Now())
	requireStoreOK(t, err)
	projection := workspaceProjectionFor(t, application, intent)
	raw, _ := json.Marshal(projection)
	if strings.Contains(string(raw), "Private journal") || strings.Contains(string(raw), "Hidden") || projection.Entries[0].EntryID != "wiki_wind" {
		t.Fatalf("unsafe focus: %s", raw)
	}
	args := map[string]any{"scope": intent.Scope, "object_ref": intent.ObjectRef}
	for _, key := range []string{"conversation_id", "origin_device_id", "track", "categories"} {
		if _, err := workspaceRPC(t, application, "tools.call", args, func(call map[string]any) { delete(call, key) }); err == nil {
			t.Errorf("accepted missing %s", key)
		}
	}
	args["conversation_id"] = "spoof"
	if _, err := workspaceRPC(t, application, "tools.call", args); err == nil {
		t.Fatal("accepted model identity")
	}
	request := wire.WorkspaceApplyRequest{Scope: intent.Scope, ObjectRef: intent.ObjectRef, RequestID: "revision1", BaseRevision: 1, ApprovalSummary: "Update the guide",
		Operations: []wire.WorkspaceChange{{Op: "update_entry", EntryID: "wiki_wind", Text: "Sail west"}, {Op: "update_entry", EntryID: "chapter_start", Text: "Find a boat"}}}
	for _, id := range []wire.WorkspaceEntryID{"mine", "wiki_hidden_boss", "wiki_wind", "chapter_hidden_chapter", "game_42"} {
		bad := request
		bad.Operations = slices.Clone(request.Operations)
		bad.Operations[1].EntryID = id
		if _, err := workspaceRPC(t, application, "actions.describe", bad); err == nil {
			t.Errorf("described out-of-scope edit %q", id)
		}
	}
	card, err := workspaceRPC(t, application, "actions.describe", request)
	requireStoreOK(t, err)
	contains(t, card.(wire.ConnectorDescribeResult).Summary, "Voyage", "Wind", "Start", "personal notes")
	_, _, err = application.guides.EditPlayer(owner, target, workspace.Edit[guide.PlayerEdit]{RequestID: "personal", ExpectedRevision: 1, Operation: guide.PlayerEdit{Note: &guide.PersonalNote{ID: "mine", ChapterID: "start", Body: "Changed by player"}}})
	requireStoreOK(t, err)
	for range 2 {
		_, err = workspaceRPC(t, application, "actions.do", request)
		requireStoreOK(t, err)
	}
	book, _, err := application.guides.Read(owner, target)
	if err != nil || book.Revision != 2 || book.PersonalNotes[0].Body != "Changed by player" || book.Entries[0].Body != "Sail west" || book.Chapters[0].Body != "Find a boat" || !slices.Contains(book.Entries[0].RelatedIDs, "hidden_boss") {
		t.Fatalf("incorrect patch: %+v %v", book, err)
	}
	request.RequestID = "stale"
	if _, err := workspaceRPC(t, application, "actions.describe", request); err == nil {
		t.Fatal("accepted stale base_revision")
	}
}

func TestWorkspaceRejectsChangedScopeAndStaleCommit(t *testing.T) {
	application := workspaceFixture(t, t.TempDir(), fixtureID)
	owner, target := collectionRef(t, fixtureID, "one")
	_, other := collectionRef(t, fixtureID, "two")
	for _, ref := range []workspace.ObjectRef{target, other} {
		createCollection(t, application.collections, ref, collection.Operation{Kind: collection.Add, AppID: 42})
	}
	intent, err := application.refs.issue(target, "summary", time.Now())
	requireStoreOK(t, err)
	second, err := application.refs.issue(other, "summary", time.Now())
	requireStoreOK(t, err)
	request := wire.WorkspaceApplyRequest{Scope: intent.Scope, ObjectRef: intent.ObjectRef, RequestID: "approved", BaseRevision: 1, ApprovalSummary: "Shortlist a game",
		Operations: []wire.WorkspaceChange{{Op: "update_entry", EntryID: "game_42", Text: "shortlisted"}}}
	for _, id := range []wire.WorkspaceEntryID{"personal_notes", "exclude", "remove_exclude", "global", "game_99"} {
		bad := request
		bad.Operations = []wire.WorkspaceChange{{Op: "update_entry", EntryID: id, Text: "shortlisted"}}
		if _, err := workspaceRPC(t, application, "actions.describe", bad); err == nil {
			t.Fatalf("accepted %s", id)
		}
	}
	_, err = workspaceRPC(t, application, "actions.describe", request)
	requireStoreOK(t, err)
	swapped := request
	swapped.ObjectRef = second.ObjectRef
	for _, method := range []string{"actions.describe", "actions.do"} {
		if _, err := workspaceRPC(t, application, method, swapped); err == nil {
			t.Fatalf("accepted object substitution (%s)", method)
		}
	}
	_, _, err = application.collections.annotate(owner, target, workspace.Edit[collection.PersonalEdit]{RequestID: "private", ExpectedRevision: 1,
		Operation: collection.PersonalEdit{AppID: 42, Note: new("Player note"), Locked: new(true)}})
	requireStoreOK(t, err)
	if _, err := workspaceRPC(t, application, "actions.do", request); err == nil {
		t.Fatal("approved edit overwrote a concurrent player change")
	}
	current, err := application.collections.read(owner, target)
	if err != nil || current.Items[0].UserNote != "Player note" || current.Items[0].State != collection.Candidate {
		t.Fatal("personal edit lost", current, err)
	}
	projection := workspaceProjectionFor(t, application, intent)
	if strings.Contains(fmt.Sprint(projection.Entries), "Player note") {
		t.Fatal("leaked personal note")
	}
}

func TestWorkspaceConnectorTransportAndPendingPolicy(t *testing.T) {
	fake, application := newFakeSteam(t, time.Second), &app{}
	host := startCacheHost(t, application, fake.http, fake.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q}`, fixtureID), time.Now)
	owner, _ := workspace.AccountScope(fixtureID)
	target := createGuideFixture(t, application.guides, owner)
	intent, err := application.refs.issue(target, "wiki_wind", time.Now())
	requireStoreOK(t, err)
	call := map[string]any{"contribution": extensionID, "track": "main", "categories": []string{}, "conversation_id": "bound-guide", "origin_device_id": "dev_phone",
		"name": workspaceReadName, "args": map[string]any{"scope": intent.Scope, "object_ref": intent.ObjectRef}}
	var result wire.ConnectorCallResult
	requireStoreOK(t, host.Call("connector.tools.call", call, &result))
	requireStoreOK(t, wire.ValidateJSON("WorkspaceProjection", []byte(result.Text)))
	request := wire.WorkspaceApplyRequest{Scope: intent.Scope, ObjectRef: intent.ObjectRef, RequestID: wire.WorkspaceRequestID(strings.Repeat("a", 64)), BaseRevision: 1, ApprovalSummary: "Add route",
		Operations: []wire.WorkspaceChange{{Op: "add_entry", EntryID: "wiki_route", Text: "Route\nWalk east"}}}
	call["name"], call["args"] = workspaceApplyName, request
	var card wire.ConnectorDescribeResult
	requireStoreOK(t, host.Call("connector.actions.describe", call, &card))
	reader := guideFixture().ReaderState
	reader.CurrentStage = "last"
	_, _, err = application.guides.EditPlayer(owner, target, workspace.Edit[guide.PlayerEdit]{RequestID: "read-on", ExpectedRevision: 1, Operation: guide.PlayerEdit{Reader: &reader}})
	requireStoreOK(t, err)
	call["request_id"] = request.RequestID
	if err := host.Call("connector.actions.do", call, &result); err == nil {
		t.Fatal("applied a pending proposal to a different stage")
	}
	delete(call, "request_id")
	request.RequestID = wire.WorkspaceRequestID(strings.Repeat("b", 64))
	call["args"] = request
	requireStoreOK(t, host.Call("connector.actions.describe", call, &card))
	call["request_id"] = request.RequestID
	requireStoreOK(t, host.Call("connector.actions.do", call, &result))
	requireStoreOK(t, wire.ValidateJSON("WorkspaceApplyResult", []byte(result.Text)))
	book, _, err := application.guides.Read(owner, target)
	if err != nil || book.Revision != 2 || len(book.Entries) != 3 || book.Entries[2].Stage != "last" {
		t.Fatal("fresh approval did not add the entry at the new stage", err)
	}
}

func TestWorkspaceConcurrentApprovalReplay(t *testing.T) {
	application := workspaceFixture(t, t.TempDir(), fixtureID)
	target, intent := scenarioCollection(t, application, collection.Backlog)
	var notifications atomic.Int32
	application.work.notify = func(string) error { notifications.Add(1); return nil }
	request := wire.WorkspaceApplyRequest{Scope: intent.Scope, ObjectRef: intent.ObjectRef, RequestID: "race", BaseRevision: 1, ApprovalSummary: "Shortlist two",
		Operations: []wire.WorkspaceChange{{Op: "update_entry", EntryID: "game_42", Text: "shortlisted"}, {Op: "update_entry", EntryID: "game_43", Text: "shortlisted"}}}
	_, err := workspaceRPC(t, application, "actions.describe", request)
	requireStoreOK(t, err)
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			if _, err := workspaceRPC(t, application, "actions.do", request); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	list, err := application.collections.read(target.Scope(), target)
	if err != nil || list.Revision != 2 || notifications.Load() != 1 || list.Items[0].State != collection.Shortlisted || list.Items[1].State != collection.Shortlisted {
		t.Fatalf("concurrent replay: revision=%d notifications=%d err=%v", list.Revision, notifications.Load(), err)
	}
}
