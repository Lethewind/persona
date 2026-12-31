package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func renderPage(t *testing.T, program ext.Program, page, locale, state string) *wire.View {
	t.Helper()
	renderer := program.UI[page].Render
	if renderer == nil {
		t.Fatalf("missing renderer for %s", page)
	}
	view, err := renderer(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: page,
		Locale:       locale,
		State:        state,
	}})
	if err != nil {
		t.Fatal(err)
	}
	assertValidView(t, view)
	return view
}

func assertValidView(t *testing.T, view *wire.View) {
	t.Helper()
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckViewJSON(raw); err != nil {
		t.Fatalf("invalid declarative view: %v\n%s", err, raw)
	}
}

func TestUnavailableStoreNeverShowsSuccess(t *testing.T) {
	program := Program()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		view := renderPage(t, program, InboxPage, locale, "")
		raw, _ := json.Marshal(view)
		words := wordsFor(locale)
		if !strings.Contains(string(raw), words.text("unavailable")) {
			t.Fatalf("%s missing unavailable message: %s", locale, raw)
		}
		if strings.Contains(string(raw), words.text("saved")) || !view.NoCache {
			t.Fatalf("%s advertises a save or allows caching: %s", locale, raw)
		}
		result, err := program.UI[InboxPage].Action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: InboxPage, Action: actionSave, Locale: locale,
			Values: map[string]string{"note": "must not disappear into memory"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if result.Toast != "" || result.Conversation != nil {
			t.Fatalf("%s unavailable action reported success: %+v", locale, result)
		}
	}
}

func TestLocalizedDeclarativeViewAndIdempotentAction(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		t.Run(locale, func(t *testing.T) {
			store := newFixtureStore()
			service := newTestService(t, store)
			program := programWithService(service)
			words := wordsFor(locale)
			initial := renderPage(t, program, InboxPage, locale, "")
			if initial.Title != words.text("title") || !initial.NoCache {
				t.Fatalf("initial view=%+v", initial)
			}
			if raw, _ := json.Marshal(initial); !strings.Contains(string(raw), words.text("form_note")) ||
				!strings.Contains(string(raw), words.text("save")) {
				t.Fatalf("form labels missing: %s", raw)
			}

			secret := "sensitive-note-" + locale
			params := wire.UIParams{
				Contribution: InboxPage,
				Action:       actionSave,
				Locale:       locale,
				State:        initial.State,
				Values: map[string]string{
					"note":         secret,
					"owner":        "owner-b",
					"installation": "installation-b",
				},
			}
			action := program.UI[InboxPage].Action
			first, err := action(context.Background(), &ext.UIRequest{UIParams: params})
			if err != nil {
				t.Fatal(err)
			}
			if first.Toast != words.text("saved") || first.Conversation != nil || first.View == nil {
				t.Fatalf("first action=%+v", first)
			}
			assertValidView(t, first.View)

			// The same request models a lost action reply: same state operation ID and same field values.
			second, err := action(context.Background(), &ext.UIRequest{UIParams: params})
			if err != nil {
				t.Fatal(err)
			}
			if second.Toast != words.text("duplicate") || second.Conversation != nil {
				t.Fatalf("duplicate action=%+v", second)
			}
			assertValidView(t, second.View)
			if store.count(testScope) != 1 || store.count(otherOwner) != 0 || store.count(otherInstall) != 0 {
				t.Fatalf("wrong scope or duplicate rows: main=%d other-owner=%d other-install=%d",
					store.count(testScope), store.count(otherOwner), store.count(otherInstall))
			}
			for _, resultView := range []*wire.View{first.View, second.View} {
				raw, _ := json.Marshal(resultView)
				if strings.Contains(string(raw), secret) {
					t.Fatalf("saved sensitive note leaked into the active view: %s", raw)
				}
				if !strings.Contains(string(raw), words.count("sensitive_count", 1)) {
					t.Fatalf("sensitive count missing: %s", raw)
				}
			}

			card := renderPage(t, program, ActiveCard, locale, "")
			cardRaw, _ := json.Marshal(card)
			if strings.Contains(string(cardRaw), secret) || !strings.Contains(string(cardRaw), words.count("card_private", 1)) {
				t.Fatalf("card leaked content or missed count: %s", cardRaw)
			}
			reopened := renderPage(t, program, InboxPage, locale, first.View.State)
			if raw, _ := json.Marshal(reopened); strings.Contains(string(raw), secret) {
				t.Fatalf("reopened page leaked the note: %s", raw)
			}
		})
	}
}

func TestFailedSaveKeepsTheDraftAndNeverSaysSaved(t *testing.T) {
	store := newFixtureStore()
	store.insertErr = errFixtureUnavailable
	service := newTestService(t, store)
	program := programWithService(service)
	initial := renderPage(t, program, InboxPage, "en", "")
	const draft = "keep this draft after a failure"
	result, err := program.UI[InboxPage].Action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: InboxPage, Action: actionSave, Locale: "en", State: initial.State,
		Values: map[string]string{"note": draft},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if result.Toast != "" || result.Conversation != nil {
		t.Fatalf("failed save reported success: %+v", result)
	}
	raw, _ := json.Marshal(result.View)
	if !strings.Contains(string(raw), draft) || !strings.Contains(string(raw), wordsFor("en").text("save_failed")) {
		t.Fatalf("draft or failure message missing: %s", raw)
	}
	if !result.View.NoCache {
		t.Fatal("a view carrying a draft must not be cached")
	}
}

func TestInvalidInputDoesNotCreateOrAdvanceOperation(t *testing.T) {
	store := newFixtureStore()
	service := newTestService(t, store)
	program := programWithService(service)
	initial := renderPage(t, program, InboxPage, "en", "")
	result, err := program.UI[InboxPage].Action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: InboxPage, Action: actionSave, Locale: "en", State: initial.State,
		Values: map[string]string{"note": "   ", "link": "ftp://example.com/note"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if result.Toast != "" || store.count(testScope) != 0 {
		t.Fatalf("invalid input stored or toasted: toast=%q count=%d", result.Toast, store.count(testScope))
	}
	if result.View.State != initial.State {
		t.Fatal("operation advanced after validation failure; a corrected retry must reuse it")
	}
	raw, _ := json.Marshal(result.View)
	if !strings.Contains(string(raw), wordsFor("en").text("invalid")) {
		t.Fatalf("validation message missing: %s", raw)
	}
}

func fieldValue(view *wire.View, name string) (string, bool) {
	for _, section := range view.Sections {
		for _, item := range section.Items {
			if item.Type == wire.ComponentField && item.Name == name {
				return item.Value, true
			}
		}
	}
	return "", false
}

func TestOversizedFailedDraftIsOmittedFromLegacyView(t *testing.T) {
	linkBase := "https://example.com/"
	tests := []struct {
		name      string
		field     string
		note      string
		link      string
		oversized string
	}{
		{
			name: "note", field: "note",
			note:      strings.Repeat("長", fieldValueMost+1),
			oversized: strings.Repeat("長", fieldValueMost+1),
		},
		{
			name: "link", field: "link",
			link:      linkBase + strings.Repeat("a", fieldValueMost+1-len(linkBase)),
			oversized: linkBase + strings.Repeat("a", fieldValueMost+1-len(linkBase)),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := newFixtureStore()
			store.insertErr = errFixtureUnavailable
			service := newTestService(t, store)
			program := programWithService(service)
			initial := renderPage(t, program, InboxPage, "en", "")
			result, err := program.UI[InboxPage].Action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: InboxPage, Action: actionSave, Locale: "en", State: initial.State, UIVersion: 3,
				Values: map[string]string{"note": test.note, "link": test.link},
			}})
			if err != nil {
				t.Fatal(err)
			}
			if result.View == nil {
				t.Fatal("legacy client did not receive a full view")
			}
			assertValidView(t, result.View)
			value, found := fieldValue(result.View, test.field)
			if !found || value != "" {
				t.Fatalf("oversized %s value was restored: found=%v value bytes=%d", test.field, found, len(value))
			}
			raw, _ := json.Marshal(result.View)
			if strings.Contains(string(raw), test.oversized) {
				t.Fatalf("oversized draft leaked into the rejected field value: %s", raw)
			}
			if !strings.Contains(string(raw), wordsFor("en").text("draft_too_large")) {
				t.Fatalf("missing draft-size explanation: %s", raw)
			}
		})
	}
}

func TestOversizedFailedDraftUsesPartialErrorUpdate(t *testing.T) {
	store := newFixtureStore()
	store.insertErr = errFixtureUnavailable
	service := newTestService(t, store)
	program := programWithService(service)
	initial := renderPage(t, program, InboxPage, "en", "")
	note := strings.Repeat("a", fieldValueMost+1)
	result, err := program.UI[InboxPage].Action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: InboxPage, Action: actionSave, Locale: "en", State: initial.State, UIVersion: 5,
		Values: map[string]string{"note": note},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if result.View != nil || len(result.Items) != 1 || result.Items[0].Key != "capture-problem" {
		t.Fatalf("expected only the error row to update: %+v", result)
	}
	raw, _ := json.Marshal(result)
	if err := wire.ValidateJSON("ActionResult", raw); err != nil {
		var validation *wire.ValidationError
		if errors.As(err, &validation) {
			t.Fatalf("invalid partial action result: %v\n%s", validation.Errors, raw)
		}
		t.Fatalf("invalid partial action result: %v\n%s", err, raw)
	}
	if strings.Contains(string(raw), note) {
		t.Fatalf("partial update echoed the oversized draft: %s", raw)
	}
}

func TestServiceReturnsStoreErrorsAsValues(t *testing.T) {
	service := newTestService(t, newFixtureStore())
	if _, err := service.Active(context.Background()); err != nil {
		t.Fatal(err)
	}
	store := newFixtureStore()
	store.listErr = errors.New("read failed")
	service = newTestService(t, store)
	if _, err := service.Active(context.Background()); err == nil {
		t.Fatal("Active hid a store failure")
	}
	if _, err := service.Brief(context.Background(), testCurrentTime.Add(-time.Hour)); err == nil {
		t.Fatal("Brief hid a store failure")
	}
}

func findComponent(view *wire.View, key string) (wire.Component, bool) {
	for _, section := range view.Sections {
		for _, item := range section.Items {
			if item.Key == key {
				return item, true
			}
		}
	}
	return wire.Component{}, false
}

func findSection(view *wire.View, key string) (wire.Section, bool) {
	for _, section := range view.Sections {
		if section.Key == key {
			return section, true
		}
	}
	return wire.Section{}, false
}

func actionView(t *testing.T, program ext.Program, action, state string, values map[string]string) *wire.View {
	t.Helper()
	result, err := program.UI[InboxPage].Action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: InboxPage, Action: action, Locale: "en", State: state, Values: values,
	}})
	if err != nil {
		t.Fatalf("action %s: %v", action, err)
	}
	if result.View == nil {
		t.Fatalf("action %s returned no view: %+v", action, result)
	}
	assertValidView(t, result.View)
	return result.View
}

func TestOwnerHistoryOpensPaginatedRowsAndDetail(t *testing.T) {
	store := newFixtureStore()
	service := newTestService(t, store)
	now := testCurrentTime
	for i := range 3 {
		capture := Capture{
			ID: CaptureID(fmt.Sprintf("cap_hist_%d", i)), ClientOperationID: OperationID(fmt.Sprintf("op-hist-%d", i)),
			CreatedAt: now.Add(-time.Duration(i) * time.Minute), UpdatedAt: now,
			Source: SourceWeb, Kind: KindText, Text: "owner-only secret " + fmt.Sprintf("%d", i), SpaceHint: "work",
			Status: StatusNew,
		}
		store.put(testScope, capture)
	}
	program := programWithService(service)
	initial := renderPage(t, program, InboxPage, "en", "")

	// The default page keeps the privacy-safe active projection and offers an explicit history entry.
	if _, ok := findComponent(initial, "capture-history-open-button"); !ok {
		t.Fatal("history entry button missing")
	}
	if strings.Contains(mustMarshalView(t, initial), "owner-only secret") {
		t.Fatal("owner text leaked before history was opened")
	}

	history := actionView(t, program, actionHistory, initial.State, nil)
	if _, ok := findSection(history, "capture-history"); !ok {
		t.Fatal("history section missing")
	}
	rawHistory := mustMarshalView(t, history)
	if !strings.Contains(rawHistory, "owner-only secret 0") || !strings.Contains(rawHistory, "work") {
		t.Fatalf("history did not show owner content or space hint: %s", rawHistory)
	}

	// The operation id is preserved across navigation so a later save still replays the same receipt.
	var state pageState
	if err := json.Unmarshal([]byte(history.State), &state); err != nil {
		t.Fatal(err)
	}
	if state.Operation == "" {
		t.Fatal("operation was lost in history state")
	}

	detail := actionView(t, program, actionDetail, history.State, map[string]string{"id": "cap_hist_0"})
	rawDetail := mustMarshalView(t, detail)
	if !strings.Contains(rawDetail, "owner-only secret 0") || !strings.Contains(rawDetail, "work") ||
		!strings.Contains(rawDetail, wordsFor("en").text("status_new")) {
		t.Fatalf("detail did not render full owner fields: %s", rawDetail)
	}
	if _, ok := findComponent(detail, "capture-detail-back"); !ok {
		t.Fatal("detail back button missing")
	}

	back := actionView(t, program, actionBack, detail.State, nil)
	if _, ok := findSection(back, "capture-history"); !ok {
		t.Fatal("back did not return to history")
	}
	home := actionView(t, program, actionHome, back.State, nil)
	if _, ok := findSection(home, "capture-history"); ok {
		t.Fatal("home did not close history")
	}
}

func mustMarshalView(t *testing.T, view *wire.View) string {
	t.Helper()
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestSpaceHintIsSavedAndShownInOwnerDetail(t *testing.T) {
	store := newFixtureStore()
	service := newTestService(t, store)
	program := programWithService(service)
	initial := renderPage(t, program, InboxPage, "en", "")
	state := initial.State
	saved := actionView(t, program, actionSave, state, map[string]string{"note": "space note", "space": "work"})
	var opState pageState
	if err := json.Unmarshal([]byte(state), &opState); err != nil {
		t.Fatal(err)
	}
	stored, ok, err := service.Operation(context.Background(), OperationID(opState.Operation))
	if err != nil || !ok || stored.SpaceHint != "work" {
		t.Fatalf("space hint not stored: %+v ok=%v err=%v", stored, ok, err)
	}
	history := actionView(t, program, actionHistory, saved.State, nil)
	if !strings.Contains(mustMarshalView(t, history), "work") {
		t.Fatal("space hint missing from history row")
	}
	detail := actionView(t, program, actionDetail, history.State, map[string]string{"id": string(stored.ID)})
	if !strings.Contains(mustMarshalView(t, detail), "work") {
		t.Fatal("space hint missing from detail")
	}
}

func TestBareDomainLinkGetsHTTPScheme(t *testing.T) {
	store := newFixtureStore()
	service := newTestService(t, store)
	program := programWithService(service)
	initial := renderPage(t, program, InboxPage, "en", "")
	actionView(t, program, actionSave, initial.State, map[string]string{
		"note": "", "link": "example.com/path",
	})
	var state pageState
	if err := json.Unmarshal([]byte(initial.State), &state); err != nil {
		t.Fatal(err)
	}
	stored, ok, err := service.Operation(context.Background(), OperationID(state.Operation))
	if err != nil || !ok {
		t.Fatalf("lookup: ok=%v err=%v", ok, err)
	}
	if stored.URL != "https://example.com/path" || stored.Kind != KindURL {
		t.Fatalf("URL=%q kind=%s", stored.URL, stored.Kind)
	}

	// A single label that is neither localhost nor an IP is not a domain and stays invalid.
	invalid := renderPage(t, program, InboxPage, "en", "")
	result, err := program.UI[InboxPage].Action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: InboxPage, Action: actionSave, Locale: "en", State: invalid.State,
		Values: map[string]string{"link": "notadomain"},
	}})
	if err != nil || result.Toast != "" || store.count(testScope) != 1 {
		t.Fatalf("invalid bare host reported success: result=%+v err=%v rows=%d", result, err, store.count(testScope))
	}
}

func TestAttentionBadgeCountsOnlyNewAndFailed(t *testing.T) {
	store := newFixtureStore()
	now := testCurrentTime
	seedRow(store, testScope, 1, StatusNew, "new body", Classification{}, now)
	seedRow(store, testScope, 2, StatusSorted, "sorted body", taggedClassification("health"), now)
	seedRow(store, testScope, 3, StatusFailed, "failed body", Classification{}, now)
	service := newTestService(t, store)
	program := programWithService(service)

	active, err := service.Active(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if active.Attention != 2 || active.Waiting != 3 {
		t.Fatalf("attention=%d waiting=%d, want 2 and 3", active.Attention, active.Waiting)
	}

	inbox := renderPage(t, program, InboxPage, "en", "")
	raw := mustMarshalView(t, inbox)
	words := wordsFor("en")
	if !strings.Contains(raw, words.count("attention_count", 2)) {
		t.Fatalf("attention label missing: %s", raw)
	}
	if !strings.Contains(raw, `"badge":{"text":"2","tone":"caution"}`) {
		t.Fatalf("badge did not show 2: %s", raw)
	}
	if strings.Contains(raw, words.count("waiting_count", 3)) {
		t.Fatal("badge reused the sorted-inclusive waiting count")
	}

	card := renderPage(t, program, ActiveCard, "en", "")
	cardRaw := mustMarshalView(t, card)
	if !strings.Contains(cardRaw, `"value":"2"`) || !strings.Contains(cardRaw, words.count("card_attention", 2)) {
		t.Fatalf("card metric not attention: %s", cardRaw)
	}
}

func TestNavigationPreservesDraftsAndOperationID(t *testing.T) {
	store := newFixtureStore()
	service := newTestService(t, store)
	now := testCurrentTime
	store.put(testScope, Capture{
		ID: CaptureID("cap_draft"), ClientOperationID: OperationID("op-draft-000001"),
		CreatedAt: now, UpdatedAt: now, Source: SourceWeb, Kind: KindText, Text: "body", Status: StatusNew,
	})
	program := programWithService(service)
	initial := renderPage(t, program, InboxPage, "en", "")
	var initialState pageState
	if err := json.Unmarshal([]byte(initial.State), &initialState); err != nil {
		t.Fatal(err)
	}

	history := actionView(t, program, actionHistory, initial.State, map[string]string{
		"note": "unsaved draft", "link": "example.com", "space": "work",
	})
	note, ok := fieldValue(history, "note")
	if !ok || note != "unsaved draft" {
		t.Fatalf("draft note lost: %q ok=%v", note, ok)
	}
	link, _ := fieldValue(history, "link")
	if link != "example.com" {
		t.Fatalf("draft link lost: %q", link)
	}
	space, _ := fieldValue(history, "space")
	if space != "work" {
		t.Fatalf("draft space lost: %q", space)
	}
	if !strings.Contains(history.State, initialState.Operation) {
		t.Fatalf("operation changed across navigation: %s", history.State)
	}

	draftValues := map[string]string{"note": "unsaved draft", "link": "example.com", "space": "work", "id": "cap_draft"}
	detail := actionView(t, program, actionDetail, history.State, draftValues)
	back := actionView(t, program, actionBack, detail.State, draftValues)
	if note, _ := fieldValue(back, "note"); note != "unsaved draft" {
		t.Fatalf("draft lost after detail/back: %q", note)
	}
	if !strings.Contains(back.State, initialState.Operation) {
		t.Fatal("operation id changed across detail/back")
	}
}

func TestOversizedDraftStaysEditableWhenOpeningHistory(t *testing.T) {
	const prefix = "https://example.com/"
	for _, test := range []struct {
		field string
		draft string
	}{
		{"note", strings.Repeat("長", fieldValueMost)},
		{"link", prefix + strings.Repeat("a", fieldValueMost-len(prefix))},
	} {
		t.Run(test.field, func(t *testing.T) {
			store := newFixtureStore()
			service := newTestService(t, store)
			program := programWithService(service)
			initial := renderPage(t, program, InboxPage, "en", "")
			button, ok := findComponent(initial, "capture-history-open-button")
			if !ok || button.Action == nil || !button.Action.Submit {
				t.Fatal("opening history must submit the current draft")
			}
			var state pageState
			if err := json.Unmarshal([]byte(initial.State), &state); err != nil {
				t.Fatal(err)
			}
			values := map[string]string{test.field: test.draft}
			history := actionView(t, program, button.Action.ID, initial.State, values)
			if value, ok := fieldValue(history, test.field); !ok || value != test.draft {
				t.Fatal("navigation lost a draft at the field limit")
			}

			// One more character must leave the original page and its local edits in place.
			values[test.field] += "x"
			params := wire.UIParams{Contribution: InboxPage, Action: button.Action.ID, Locale: "en", State: initial.State, Values: values}
			action := program.UI[InboxPage].Action
			warning := wordsFor("en").text("draft_before_leaving")
			for _, version := range []int{4, 5} {
				params.UIVersion = version
				result, err := action(t.Context(), &ext.UIRequest{UIParams: params})
				if err != nil {
					t.Fatal(err)
				}
				want := &wire.ActionResult{Toast: warning}
				if version >= 5 {
					want = &wire.ActionResult{Items: []wire.Component{{Type: wire.ComponentText, Key: "capture-problem", Text: warning}}}
				}
				if !reflect.DeepEqual(result, want) || store.count(testScope) != 0 {
					t.Fatalf("UI %d must only show the warning, got %+v", version, result)
				}
				raw, err := json.Marshal(result)
				if err != nil || wire.ValidateJSON("ActionResult", raw) != nil {
					t.Fatalf("invalid navigation response: %s, %v", raw, err)
				}
			}
			params.Action = actionSave
			values[test.field] += "y"
			if result, err := action(t.Context(), &ext.UIRequest{UIParams: params}); err != nil || result.Toast != wordsFor("en").text("saved") {
				t.Fatalf("save after editing: %+v, %v", result, err)
			}
			saved, ok, err := service.Operation(t.Context(), OperationID(state.Operation))
			if err != nil || !ok || saved.Text != values["note"] || saved.URL != values["link"] || store.count(testScope) != 1 {
				t.Fatalf("edited %s missing under the original operation: found=%v err=%v", test.field, ok, err)
			}
		})
	}
}

func TestHistoryCursorStaysOnPageAcrossDetailAndRefresh(t *testing.T) {
	store := newFixtureStore()
	service := newTestService(t, store)
	now := testCurrentTime
	for i := range historyEntryMost + 1 {
		id := CaptureID(fmt.Sprintf("cap_page_%02d", i))
		store.put(testScope, Capture{
			ID: id, ClientOperationID: OperationID(fmt.Sprintf("op-page-%02d", i)),
			CreatedAt: now.Add(-time.Duration(i) * time.Minute), UpdatedAt: now,
			Source: SourceWeb, Kind: KindText, Text: "page body", Status: StatusNew,
		})
	}
	program := programWithService(service)
	initial := renderPage(t, program, InboxPage, "en", "")
	page1 := actionView(t, program, actionHistory, initial.State, nil)
	raw1 := mustMarshalView(t, page1)
	if !strings.Contains(raw1, "cap_page_00") || !strings.Contains(raw1, "cap_page_19") {
		t.Fatal("first page must contain the newest 20 rows")
	}
	if _, ok := findComponent(page1, "capture-history-older"); !ok {
		t.Fatal("older button missing on page 1")
	}

	page2 := actionView(t, program, actionOlder, page1.State, nil)
	raw2 := mustMarshalView(t, page2)
	if !strings.Contains(raw2, "cap_page_20") {
		t.Fatal("second page must contain the oldest row")
	}
	if strings.Contains(raw2, "cap_page_00") {
		t.Fatal("second page repeated a first-page row")
	}
	if _, ok := findComponent(page2, "capture-history-older"); ok {
		t.Fatal("older button must be absent on the last page")
	}
	if _, ok := findComponent(page2, "capture-history-newer"); !ok {
		t.Fatal("newer button missing on an older page")
	}

	// Opening detail and returning re-renders the same start cursor instead of advancing to a new page.
	detail := actionView(t, program, actionDetail, page2.State, map[string]string{"id": "cap_page_20"})
	back := actionView(t, program, actionBack, detail.State, nil)
	if raw := mustMarshalView(t, back); !strings.Contains(raw, "cap_page_20") || strings.Contains(raw, "cap_page_00") {
		t.Fatal("detail/back changed the history page")
	}

	// Re-rendering the stored state (a client refresh) keeps the same page.
	refreshed := renderPage(t, program, InboxPage, "en", back.State)
	if raw := mustMarshalView(t, refreshed); !strings.Contains(raw, "cap_page_20") || strings.Contains(raw, "cap_page_00") {
		t.Fatal("refresh changed the history page")
	}

	firstAgain := actionView(t, program, actionNewer, back.State, nil)
	if raw := mustMarshalView(t, firstAgain); !strings.Contains(raw, "cap_page_00") || strings.Contains(raw, "cap_page_20") {
		t.Fatal("newer did not return to the first page")
	}
}

func TestHistoryAndDetailKeepLongStringsWithinViewLimit(t *testing.T) {
	store := newFixtureStore()
	service := newTestService(t, store)
	longURL := "https://example.com/" + strings.Repeat("a", urlMost-20)
	store.put(testScope, Capture{
		ID: CaptureID("cap_long"), ClientOperationID: OperationID("op-long-0000001"),
		CreatedAt: testCurrentTime, UpdatedAt: testCurrentTime, Source: SourceWeb, Kind: KindText,
		Text: strings.Repeat("長", fieldValueMost+1), URL: longURL, Status: StatusNew,
	})
	program := programWithService(service)
	initial := renderPage(t, program, InboxPage, "en", "")
	history := actionView(t, program, actionHistory, initial.State, nil) // validates the view schema
	section, ok := findSection(history, "capture-history")
	if !ok {
		t.Fatal("history section missing")
	}
	foundTitle := false
	for _, item := range section.Items {
		if strings.HasPrefix(item.Key, "capture-history-entry-") {
			foundTitle = true
			if utf8.RuneCountInString(item.Title) > fieldValueMost {
				t.Fatalf("history title exceeds the limit: %d", utf8.RuneCountInString(item.Title))
			}
		}
	}
	if !foundTitle {
		t.Fatal("long capture row missing from history")
	}
	detail := actionView(t, program, actionDetail, history.State, map[string]string{"id": "cap_long"})
	assertValidView(t, detail)
	chunks := 0
	for _, item := range detail.Sections[len(detail.Sections)-1].Items {
		if strings.HasPrefix(item.Key, "capture-detail-url-") {
			chunks++
			if utf8.RuneCountInString(item.Text) > fieldValueMost {
				t.Fatalf("URL chunk exceeds limit: %d", utf8.RuneCountInString(item.Text))
			}
		}
	}
	if chunks < 2 {
		t.Fatalf("long URL was not chunked into multiple components: %d chunks", chunks)
	}
}

func TestDetailOriginIsFormatted(t *testing.T) {
	store := newFixtureStore()
	store.put(testScope, Capture{
		ID: CaptureID("cap_origin"), ClientOperationID: OperationID("op-origin-0001"),
		CreatedAt: testCurrentTime, UpdatedAt: testCurrentTime, Source: SourceWeb, Kind: KindText,
		Text: "x", Status: StatusNew,
	})
	program := programWithService(newTestService(t, store))
	initial := renderPage(t, program, InboxPage, "en", "")
	history := actionView(t, program, actionHistory, initial.State, nil)
	detail := actionView(t, program, actionDetail, history.State, map[string]string{"id": "cap_origin"})
	raw := mustMarshalView(t, detail)
	if strings.Contains(raw, "{source}") || strings.Contains(raw, "{kind}") {
		t.Fatalf("origin line still has placeholders: %s", raw)
	}
	if !strings.Contains(raw, "web") || !strings.Contains(raw, "text") {
		t.Fatalf("origin line missing values: %s", raw)
	}
}
