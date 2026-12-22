package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/guide"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/workspace"
)

func TestGuideToolsReturnOnlyRequestedVisibleData(t *testing.T) {
	store := NewGuideStore("")
	owner := workspace.PublicScope()
	target, _ := guideRef(owner, 42)
	book := guideFixture()
	for index := range 50 {
		id := fmt.Sprintf("extra%d", index)
		book.Entries = append(book.Entries, guide.Entry{ID: id, Title: id, Stage: "first", Body: "Big body", Kind: guide.Item, Revision: 1})
		book.Chapters = append(book.Chapters, guide.Chapter{ID: id, Title: id, Stage: "first", Body: "Big chapter"})
	}
	_, _, err := store.Create(owner, target, "create", book)
	requireStoreOK(t, err)
	tools := GuideTools{store: store, caller: owner, target: target}
	for _, tc := range []struct{ operation, args, want, excluded string }{
		{"summary", `{}`, "Start", "Open the map"},
		{"chapter", `{"id":"start"}`, "Open the map", "Wind"},
		{"entry", `{"id":"wind"}`, "Sail east", "Open the map"},
		{"search", `{"kind":"item","limit":1000}`, "extra19", "extra20"},
	} {
		value, err := tools.Read(tc.operation, json.RawMessage(tc.args))
		raw, _ := json.Marshal(value)
		if err != nil || !strings.Contains(string(raw), tc.want) {
			t.Fatalf("%s: %s, %v", tc.operation, raw, err)
		}
		for _, secret := range []string{"Private", "Hidden", "hidden_", "Big body", "Big chapter", "extra49", tc.excluded} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("%s leaked %q", tc.operation, secret)
			}
		}
	}
	for _, operation := range []string{"chapter", "entry", "all"} {
		if _, err := tools.Read(operation, json.RawMessage(`{"id":"hidden_boss"}`)); err == nil {
			t.Fatalf("unexpected read: %s", operation)
		}
	}
}

func TestGuideToolsApprovalAndReplay(t *testing.T) {
	store := NewGuideStore(t.TempDir())
	owner := workspace.PublicScope()
	target := createGuideFixture(t, store, owner)
	tools := GuideTools{store: store, caller: owner, target: target}
	for _, raw := range []string{
		`{"replace":true}`, `{"reader_state":{"pinned":false}}`, `{"personal_notes":[]}`, `{"delete_chapter_ids":["start"]}`,
		`{"entries":[{"id":"hidden_boss","title":"Unlock","kind":"boss","stage":"first"}]}`,
		`{"entries":[{"id":"new","title":"Locked","kind":"item","stage":"last"}]}`,
		`{"rows":[{"table_id":"map","row":{"id":"island","cells":["New"]}}]}`,
		`{"chapters":[{"id":"start","title":"Start","stage":"first","body":"Text","entry_ids":["hidden_boss"]}]}`,
	} {
		args := json.RawMessage(`{"base_revision":1,"request_id":"invalid","patch":` + raw + `}`)
		if _, err := tools.Describe(args); err == nil {
			t.Fatalf("accepted unsafe proposal: %s", raw)
		}
	}
	args := json.RawMessage(`{"base_revision":1,"request_id":"tool_1","patch":{"entries":[{"id":"wind","kind":"mechanic","title":"Wind","body":"Sail west","stage":"first","related_ids":["boat"]}]}}`)
	approval, err := tools.Describe(args)
	if err != nil || !strings.Contains(approval.Summary, "Voyage") || !strings.Contains(approval.Summary, "Wind") || strings.Contains(approval.Summary, "hidden") {
		t.Fatalf("approval: %q %v", approval.Summary, err)
	}
	if _, _, err := tools.Apply(approval, false); err == nil {
		t.Fatal("applied without host confirmation")
	}
	other := tools
	other.target, _ = guideRef(owner, 43)
	if _, _, err := other.Apply(approval, true); err == nil {
		t.Fatal("rebound approval to another object")
	}
	for attempt := range 2 {
		result, committed, err := tools.Apply(approval, true)
		if err != nil || result.Revision != 2 || committed != (attempt == 0) || strings.Contains(result.Summary, "hidden") {
			t.Fatalf("tool apply: %+v, %v", result, err)
		}
	}
	book, _, err := store.Read(owner, target)
	if err != nil || book.Entries[0].Body != "Sail west" || !slices.Contains(book.Entries[0].RelatedIDs, "hidden_boss") || !book.ReaderState.Pinned || book.PersonalNotes[0].Body != "Private journal" {
		t.Fatalf("revision lost data: %+v, %v", book, err)
	}
	var conflict *workspace.ErrRevisionConflict
	if _, err := tools.Describe(args); !errors.As(err, &conflict) {
		t.Fatalf("stale preview: %v", err)
	}
}

func TestGuideToolsRecheckStageAtExecution(t *testing.T) {
	store := NewGuideStore("")
	owner := workspace.PublicScope()
	target, _ := guideRef(owner, 42)
	book := guideFixture()
	book.ReaderState.SpoilerPolicy = guide.Unrestricted
	_, _, err := store.Create(owner, target, "seed", book)
	requireStoreOK(t, err)
	tools := GuideTools{store: store, caller: owner, target: target}
	args := json.RawMessage(`{"base_revision":1,"request_id":"edit","patch":{"chapters":[{"id":"hidden_chapter","title":"End","stage":"last","body":"End"}]}}`)
	approval, err := tools.Describe(args)
	requireStoreOK(t, err)
	reader := guideFixture().ReaderState
	_, _, err = store.EditPlayer(owner, target, workspace.Edit[guide.PlayerEdit]{RequestID: "restrict", ExpectedRevision: 1, Operation: guide.PlayerEdit{Reader: &reader}})
	requireStoreOK(t, err)
	if _, _, err := tools.Apply(approval, true); err == nil {
		t.Fatal("approval bypassed current progress")
	}
}

func TestGuideToolReviewRequiresVisiblePendingCandidates(t *testing.T) {
	store := NewGuideStore("")
	owner := workspace.PublicScope()
	target := createGuideFixture(t, store, owner)
	tools := GuideTools{store: store, caller: owner, target: target}
	post := gameNewsItem{AppID: 42, GID: "123", Date: 500, Title: "Wind and Hidden Kraken"}
	_, _, err := store.TrackNews(owner, target, 1, "news", post, false)
	requireStoreOK(t, err)
	args := `{"base_revision":2,"request_id":"check","patch":{"review":{"gid":"123","date":500,"entry_ids":["wind"]}}}`
	for _, bad := range []string{
		strings.Replace(args, "wind", "hidden_boss", 1), strings.Replace(args, "check", "", 1),
		strings.Replace(args, `"base_revision":2,`, "", 1), strings.Replace(args, `"wind"`, strings.Repeat(`"wind",`, 16)+`"wind"`, 1),
	} {
		if _, err := tools.Describe(json.RawMessage(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	approval, err := tools.Describe(json.RawMessage(args))
	if err != nil || !strings.Contains(approval.Summary, "123") || !strings.Contains(approval.Summary, "wind") {
		t.Fatalf("unclear patch approval %q: %v", approval.Summary, err)
	}
	_, _, err = tools.Apply(approval, true)
	requireStoreOK(t, err)
	book, _, err := store.Read(owner, target)
	if err != nil || !slices.Equal(book.PatchReviews[0].ReviewedIDs, []string{"wind"}) || !book.UpdatedAt.IsZero() {
		t.Fatalf("wrong patch coverage: %v", err)
	}
}
