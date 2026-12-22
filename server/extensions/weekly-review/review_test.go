package weeklyreview

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	collection   = "/api/v1/weekly-reviews"
	detailPath   = collection + "/2026-W49"
	meetingPath  = detailPath + "/meeting"
	settingsPath = "/api/v1/weekly-review/settings"
)

var friday = time.Date(2026, 12, 4, 17, 0, 0, 0, time.UTC)

func TestStandardProgramAndManifest(test *testing.T) {
	program := Program()
	var manifest wire.Manifest
	must(test, wire.ValidateJSON("Manifest", Manifest))
	must(test, json.Unmarshal(Manifest, &manifest))
	if manifest.ID != program.ID || manifest.Version != program.Version || program.Init == nil || program.HTTP == nil || program.UI["reviews"].Action == nil || !bytes.Equal(program.Manifest, Manifest) {
		test.Fatal("entry and manifest disagree")
	}
	expected := []string{"appointments.read", "appointments.manage", "appointments.call", "models", "models.catalog.read", "notify", "style.read", "todos.read"}
	for _, selector := range []string{"owner_activity", "owner_words", "agent_conclusions", "owner_agent_words", "chat_days", "project_activity", "meeting_minutes"} {
		expected = append(expected, "activity.read:"+selector)
	}
	slices.Sort(expected)
	slices.Sort(manifest.Permissions.Hub)
	if !slices.Equal(expected, manifest.Permissions.Hub) || manifest.Permissions.HubAPI {
		test.Fatalf("grants: %+v", manifest.Permissions)
	}
	wantStorage := &wire.StoragePermission{Keys: []string{"settings", "index", "schedule", "pushed", "meeting"}, Patterns: []string{"review.*", "digest.*"}, Blobs: true}
	if !reflect.DeepEqual(manifest.Permissions.Storage, wantStorage) {
		test.Fatalf("storage permissions: %+v", manifest.Permissions.Storage)
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		if !json.Valid(Locales[lang]) {
			test.Fatalf("missing %s", lang)
		}
		for key := range messages["zh-Hans"] {
			if textFor(lang, key, arguments{"count": "1"}) == "" {
				test.Errorf("%s missing %s", lang, key)
			}
		}
	}
	recorder := httptest.NewRecorder()
	program.HTTP.ServeHTTP(recorder, httptest.NewRequest("GET", collection, nil))
	if recorder.Code != 503 {
		test.Fatalf("pre-initialize: %d", recorder.Code)
	}
}

func TestWeeklyReviewArchiveWorksWithoutAnyModules(test *testing.T) {
	fixture := testService(test, friday)
	fixture.host.Answer("appointments.availability", func(json.RawMessage) (any, error) {
		return nil, &ext.Error{Code: "unavailable"}
	})
	fixture.send(test, "GET", collection, "", 200)
	legacy := json.RawMessage(`{"id":"2026-W49","state":"ready","from":"2026-11-28T00:00:00Z","to":"2026-12-04T17:00:00Z","version":9,"title":"Week 49","updated_at":"2026-12-04T17:01:00Z","pages":[{"kind":"summary","title":"Saved review"}],"meeting":{"state":"booked","todo_id":"legacy","at":"2026-12-05T14:00:00Z","minutes":30}}`)
	var original reviewData
	must(test, json.Unmarshal(legacy, &original))
	must(test, fixture.save(test.Context(), "review.2026-W49", legacy, ""))
	must(test, fixture.save(test.Context(), "index", reviewList{Reviews: []reviewSummary{summaryOf(original)}}, ""))
	var history reviewList
	must(test, json.Unmarshal(fixture.send(test, "GET", collection, "", 200), &history))
	var detail reviewData
	must(test, json.Unmarshal(fixture.send(test, "GET", detailPath, "", 200), &detail))
	if len(history.Reviews) != 1 || history.Reviews[0] != summaryOf(original) || !reflect.DeepEqual(detail, original) {
		test.Fatalf("archive changed without live availability: %+v %+v", history, detail)
	}
}

func TestPrivateHTTPCallerMatrix(test *testing.T) {
	for _, caller := range []struct {
		name        string
		roles       []string
		read, write bool
	}{
		{"owner", []string{"full"}, true, true},
		{"legacy device", []string{"answer"}, true, false},
		{"extension", []string{"extension"}, false, false},
		{"call scope only", []string{"extension"}, false, false},
		{"missing", nil, false, false},
		{"blank", []string{""}, false, false},
		{"duplicate", []string{"full", "full"}, false, false},
		{"conflict", []string{"answer", "full"}, false, false},
		{"joined", []string{"full, extension"}, false, false},
		{"extension identity", []string{"full"}, false, false},
		{"extension device", []string{"full"}, false, false},
		{"joined device", []string{"answer"}, false, false},
		{"duplicate device", []string{"full"}, false, false},
	} {
		test.Run(caller.name, func(test *testing.T) {
			fixture := testService(test, friday)
			must(test, fixture.saveReview(test.Context(), storedReview{reviewData: sampleReview()}))
			for _, route := range []struct {
				method, path string
				status       int
			}{
				{"GET", collection, 200}, {"HEAD", collection, 200},
				{"GET", detailPath, 200}, {"HEAD", detailPath, 200},
				{"GET", settingsPath, 200}, {"HEAD", settingsPath, 200},
				{"POST", settingsPath + "/preview", 400}, {"PUT", settingsPath, 400},
				{"POST", meetingPath, 400}, {"POST", collection, 202},
			} {
				req := httptest.NewRequest(route.method, route.path, nil)
				for _, role := range caller.roles {
					req.Header.Add(wire.HeaderRole, role)
				}
				switch caller.name {
				case "call scope only":
					req.Header.Set("X-Persona-Scopes", "extensions.call:weekly-review")
				case "extension identity":
					req.Header.Set("X-Persona-Extension", "other")
				case "extension device":
					req.Header.Set("X-Persona-Device", "extension:other")
				case "joined device":
					req.Header.Set("X-Persona-Device", "dev_phone, extension:other")
				case "duplicate device":
					req.Header.Add("X-Persona-Device", "first")
					req.Header.Add("X-Persona-Device", "second")
				}
				recorder := httptest.NewRecorder()
				fixture.handler.ServeHTTP(recorder, req)
				want := route.status
				if !caller.read || !caller.write && route.method != "GET" && route.method != "HEAD" {
					want = 403
				}
				if recorder.Code != want || want == 403 && strings.Contains(recorder.Body.String(), "Week 49") {
					test.Errorf("%s %s: got %d, want %d", route.method, route.path, recorder.Code, want)
				}
			}
		})
	}
}

func TestHTTPCompatibility(test *testing.T) {
	fixture := testService(test, friday)
	if got := fixture.send(test, "GET", collection, "", 200, "answer"); string(bytes.TrimSpace(got)) != `{"reviews":[]}` {
		test.Fatalf("empty index %s", got)
	}
	for _, id := range []string{"2026-W49", "2026-W00", "2026-W54", "2025-W53", "0000-W01", "2026-W1", "2026-w01", "2026-W49x"} {
		fixture.send(test, "GET", collection+"/"+id, "", 404)
		fixture.send(test, "POST", collection+"/"+id+"/meeting", `{"choice":"skip"}`, 404, "full")
	}
	if validWeek("2025-W53") || !validWeek("2026-W53") {
		test.Fatal("invalid ISO week 53 validation")
	}
	for _, roles := range [][]string{{""}, {"watch"}, {"answer"}, {"readonly"}, {"full,full"}, {"Full"}, {"full", "full"}, {"", "full"}, {"full", "watch"}} {
		fixture.send(test, "POST", collection, "", 403, roles...)
		fixture.send(test, "POST", meetingPath, `{}`, 403, roles...)
		fixture.send(test, "PUT", settingsPath, `{}`, 403, roles...)
	}
	var settings reviewSettings
	must(test, json.Unmarshal(fixture.send(test, "GET", settingsPath, "", 200), &settings))
	if settings != defaultSettings() {
		test.Fatalf("defaults: %+v", settings)
	}
	for _, body := range []string{`null`, `{}`, `{"enabled":null,"weekday":5,"time":"15:10","sources":{}}`, `{"enabled":true,"weekday":8,"time":"15:10","sources":{}}`, `{"enabled":true,"weekday":5,"time":"9:20","sources":{}}`, `{"enabled":true,"weekday":5,"time":"15:10","sources":{"todos":null}}`, `{"enabled":true,"weekday":5,"time":"15:10","sources":{},"call":"any"}`, `{"enabled":true,"weekday":5,"time":"15:10","sources":{},"unknown":false}`} {
		fixture.send(test, "PUT", settingsPath, body, 400, "full")
	}
	fixture.send(test, "PUT", settingsPath, strings.Repeat(" ", 8193), 413)
	fixture.send(test, "POST", meetingPath, strings.Repeat(" ", 1025), 413)
	fixture.send(test, "POST", meetingPath, strings.Repeat(" ", 1024), 400)
	body := `{"enabled":false,"weekday":4,"time":"14:30","sources":{"chats":false,"knowledge":false},"call":"notify"}`
	fixture.send(test, "PUT", settingsPath, body+strings.Repeat(" ", 8192-len(body)), 200, " full ")
	must(test, json.Unmarshal(fixture.send(test, "PUT", settingsPath, `{"enabled":false,"weekday":5,"time":"10:00","sources":{"todos":false,"newer":true}}`, 200), &settings))
	if settings.Call != reviewCallModeNotify || settings.Sources.Knowledge || settings.Sources.Chats || settings.Sources.Todos || !settings.Sources.Agents {
		test.Fatalf("omitted settings: %+v", settings)
	}
	first := fixture.send(test, "POST", collection, "", 202, "full")
	var review reviewData
	must(test, json.Unmarshal(first, &review))
	if review.Version != 1 || review.State != reviewStatePreparing || !bytes.Equal(first, fixture.send(test, "POST", collection, "", 202)) {
		test.Fatalf("not coalesced: %s", first)
	}
	fixture.send(test, "POST", meetingPath, `{"choice":"skip"}`, 409)
	for _, bad := range []string{`{`, `{"choice":"slot","extra":1}`, `{"choice":"document"} {}`} {
		fixture.send(test, "POST", meetingPath, bad, 400)
	}
	answer(fixture.host, "model.complete", func(wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		return modelAnswer(digestNarrative), nil
	})
	must(test, fixture.prepareWaiting(test.Context()))
	must(test, json.Unmarshal(fixture.send(test, "GET", detailPath, "", 200, "answer"), &review))
	if review.State != reviewStateReady || review.Meeting == nil || len(review.Meeting.Slots) != 3 {
		test.Fatalf("detail %+v", review)
	}
	fixture.send(test, "POST", meetingPath, `{"choice":"slot","at":"2026-12-04T02:00:00Z"}`, 409)
	fixture.send(test, "POST", meetingPath, `{"choice":"call"}`, 409)
	for _, bad := range []string{`{"choice":"slot"}`, `{"choice":"unknown"}`, `{"choice":"skip","at":"ignored"}`} {
		fixture.send(test, "POST", meetingPath, bad, 400)
	}
	fixture.send(test, "POST", meetingPath, `{"choice":"skip"}`, 200)
	must(test, json.Unmarshal(fixture.send(test, "POST", meetingPath, `{"choice":"document"}`, 200), &review))
	if review.Meeting.State != reviewMeetingStateDocument {
		test.Fatal("document choice lost")
	}
	fixture.host.Answer("storage.get", func(json.RawMessage) (any, error) { return nil, &ext.Error{Code: "storage_unavailable"} })
	for _, route := range []struct{ method, path, body string }{{"GET", collection, ""}, {"POST", collection, ""}, {"GET", detailPath, ""}, {"GET", settingsPath, ""}, {"PUT", settingsPath, body}, {"POST", meetingPath, `{"choice":"document"}`}} {
		fixture.send(test, route.method, route.path, route.body, 503)
	}
}

func TestScheduleSundayRolloverIntoMonday(test *testing.T) {
	zone, err := time.LoadLocation("Asia/Shanghai")
	must(test, err)
	for _, example := range []struct {
		now time.Time
		id  reviewID
	}{
		{time.Date(2026, 12, 6, 19, 59, 0, 0, zone), weekID("")},
		{time.Date(2026, 12, 7, 1, 0, 0, 0, zone), weekID("2026-W49")},
		{time.Date(2026, 12, 7, 8, 0, 0, 0, zone), weekID("2026-W49")},
		{time.Date(2026, 12, 7, 8, 1, 0, 0, zone), weekID("")},
		{time.Date(2027, 1, 4, 0, 30, 0, 0, zone), weekID("2026-W53")},
	} {
		fixture := testService(test, example.now)
		ctx := test.Context()
		must(test, fixture.save(ctx, settingKey, reviewSettings{Enabled: true, Weekday: 7, Time: "20:00"}, ""))
		must(test, fixture.schedule(ctx))
		must(test, fixture.schedule(ctx))
		var marked weekMarker
		_, err := fixture.read(ctx, scheduleKey, &marked)
		must(test, err)
		if marked.Week != example.id {
			test.Fatalf("%v: scheduled %s", example.now, marked.Week)
		}
		if example.id == (reviewID{}) {
			continue
		}
		ops := fixture.storage.transactions[1]
		if len(ops) != 3 || ops[0].Key != "schedule" || ops[1].Key != reviewKey(example.id) || ops[2].Key != "index" {
			test.Fatalf("non-atomic schedule: %v", ops)
		}
		for _, op := range ops {
			if op.Revision == nil {
				test.Fatalf("unconditional write: %s", op.Key)
			}
		}
		must(test, fixture.prepareWaiting(ctx))
		must(test, fixture.announce(ctx))
		must(test, fixture.announce(ctx))
		record, err := fixture.review(ctx, example.id)
		must(test, err)
		if record.Version != 1 || !strings.HasSuffix(record.To, "T20:00:00+08:00") || len(fixture.pushes) != 1 {
			test.Fatalf("schedule: %+v", record)
		}
		fixture.checkPush(test, "ready:"+example.id.String(), "P2")
	}
}

func (fixture *fixture) checkPush(test *testing.T, key, priority string) {
	test.Helper()
	select {
	case push := <-fixture.pushes:
		if string(push.OccurrenceKey) != key || push.PushLevel != priority || push.Destination == nil || push.Destination.Review != strings.Split(key, ":")[1] || push.Title == "" || push.Body == "" || push.UI != "" {
			test.Fatalf("push: %+v", push)
		}
	default:
		test.Fatalf("no push for %s", key)
	}
}

func TestCoalesceAndRecoverPreparing(test *testing.T) {
	fixture := testService(test, friday)
	ctx := test.Context()
	must(test, fixture.save(ctx, settingKey, reviewSettings{Enabled: true, Weekday: 5, Time: "17:00"}, ""))
	peer := newService()
	peer.hub, peer.now, peer.loc, peer.lang = fixture.hub, fixture.now, fixture.loc, fixture.lang
	var group sync.WaitGroup
	for index := range 8 {
		group.Go(func() {
			_, err := []*service{fixture.service, peer}[index%2].begin(ctx, friday, index%3 == 0)
			if err != nil {
				test.Error(err)
			}
		})
	}
	group.Wait()
	record, err := fixture.review(ctx, weekID("2026-W49"))
	must(test, err)
	if record.Version != 1 || record.State != reviewStatePreparing {
		test.Fatalf("duplicate preparation: %+v", record)
	}
	record.Meeting = &reviewMeeting{State: reviewMeetingStateBooked, At: "2026-12-05T10:00:00Z", Minutes: 30, TodoID: "legacy"}
	must(test, fixture.saveReview(ctx, record))
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_ = fixture.prepareWaiting(canceled)
	must(test, peer.prepareWaiting(ctx))
	recovered, err := peer.review(ctx, record.ID)
	must(test, err)
	if recovered.State != reviewStateReady || recovered.Version != 1 || !reflect.DeepEqual(record.Meeting, recovered.Meeting) {
		test.Fatalf("recovered: %+v", recovered)
	}
}

func TestOversizeAndAtomicReplacement(test *testing.T) {
	fixture := testService(test, friday)
	ctx := test.Context()
	original := sampleReview()
	original.Pages[0].Script = strings.Repeat("☀\n", 70000)
	must(test, fixture.saveReview(ctx, storedReview{reviewData: original}))
	loaded, err := fixture.review(ctx, original.ID)
	must(test, err)
	if loaded.blob == "" || !reflect.DeepEqual(original, loaded.reviewData) {
		test.Fatal("oversized review did not survive chunk boundaries")
	}
	pointer, _, err := fixture.load(ctx, reviewKey(original.ID))
	must(test, err)
	if len(pointer) >= ext.StorageBytesMost || !bytes.Contains(pointer, []byte(loaded.blob)) {
		test.Fatal("missing atomic blob pointer")
	}
	stale := loaded
	stale.revision = "stale"
	if err = fixture.saveReview(ctx, stale); rpcCode(err) != "storage_conflict" {
		test.Fatalf("stale CAS: %v", err)
	}
	check, err := fixture.review(ctx, original.ID)
	must(test, err)
	if check.blob != loaded.blob || !reflect.DeepEqual(original, check.reviewData) || len(fixture.storage.blobs) != 1 {
		test.Fatal("failed CAS disturbed prior blob")
	}
	loaded.reviewData = sampleReview()
	must(test, fixture.saveReview(ctx, loaded))
	if len(fixture.storage.blobs) != 0 {
		test.Fatal("old blob not retired")
	}
}

func TestIndexRetentionAndReadyReplay(test *testing.T) {
	fixture := testService(test, friday)
	ctx := test.Context()
	for offset := range keptReviews + 1 {
		review := sampleReview()
		_, _, review.ID, _ = windowAt(friday.AddDate(0, 0, (offset-keptReviews)*7), time.UTC)
		if offset == 0 {
			review.Pages[0].Lead = strings.Repeat("a", ext.StorageBytesMost+1)
		}
		must(test, fixture.saveReview(ctx, storedReview{reviewData: review}))
	}
	index, _, err := fixture.list(ctx)
	must(test, err)
	if len(index.Reviews) != 26 || index.Reviews[0].ID.String() != "2026-W49" || len(fixture.storage.blobs) != 0 {
		test.Fatal("retention lost ordering or leaked a blob")
	}
	must(test, fixture.save(ctx, scheduleKey, weekMarker{Week: weekID("2026-W49")}, ""))
	must(test, fixture.announce(ctx))
	fixture.checkPush(test, "ready:2026-W49", "P2")
	must(test, fixture.announce(ctx))
	if len(fixture.pushes) != 0 {
		test.Fatal("duplicate ready")
	}
}

func TestExtensionViews(test *testing.T) {
	fixture := testService(test, friday)
	must(test, fixture.saveReview(test.Context(), storedReview{reviewData: sampleReview()}))
	for lang := range Locales {
		for _, state := range []string{"", "settings", "2026-W49"} {
			request := wire.UIParams{Contribution: "reviews", Placement: "nav_page", Size: "regular", UIVersion: 15, Locale: lang, State: state}
			var view wire.View
			must(test, fixture.host.Call("ui.render", request, &view))
			must(test, wire.CheckView(&view))
			if len(view.Sections) == 0 || view.State != state || view.Title == "" {
				test.Fatalf("empty %s %s view", lang, state)
			}
			if state == "settings" {
				request.Action = "save"
				request.Values = map[string]string{"time": "14:00", "weekday": "4", "todos": "true", "ring": "true"}
				var action wire.ActionResult
				must(test, fixture.host.Call("ui.action", request, &action))
				if !action.Pop {
					test.Fatalf("settings not saved: %+v", action)
				}
			}
		}
	}
	request := wire.UIParams{Contribution: "reviews", Placement: "nav_page", Size: "regular", UIVersion: 15, Locale: "en", Action: "open:2026-W49"}
	var opened wire.ActionResult
	must(test, fixture.host.Call("ui.action", request, &opened))
	if opened.Push == nil || opened.Push.State != "2026-W49" {
		test.Fatal("history cannot open a review")
	}
	request.State, request.Action = opened.Push.State, "document"
	var selected wire.ActionResult
	must(test, fixture.host.Call("ui.action", request, &selected))
	if selected.View == nil || selected.View.State != request.State {
		test.Fatal("meeting action did not return the updated review")
	}
	must(test, wire.CheckView(selected.View))
	request.State, request.Action = "", "prepare"
	var prepared wire.ActionResult
	must(test, fixture.host.Call("ui.action", request, &prepared))
	if prepared.Push == nil || prepared.Push.State != opened.Push.State {
		test.Fatal("prepare should open the current week")
	}
}

func TestPreviewSettingsPreservesCurrentOmittedFields(test *testing.T) {
	fixture := testService(test, friday)
	initialBody := `{"enabled":false,"weekday":4,"time":"14:30","sources":{"chats":false,"knowledge":false},"call":"notify"}`
	var initial reviewSettings
	must(test, json.Unmarshal(fixture.send(test, "PUT", settingsPath, initialBody, 200, "full"), &initial))

	partialBody := `{"enabled":true,"weekday":5,"time":"10:00","sources":{"todos":false}}`
	var preview struct {
		Before reviewSettings `json:"before"`
		After  reviewSettings `json:"after"`
	}
	must(test, json.Unmarshal(fixture.send(test, "POST", settingsPath+"/preview", partialBody, 200, "full"), &preview))
	if preview.Before != initial {
		test.Fatalf("preview.Before = %+v, want %+v", preview.Before, initial)
	}

	var saved reviewSettings
	must(test, json.Unmarshal(fixture.send(test, "PUT", settingsPath, partialBody, 200, "full"), &saved))
	if preview.After != saved {
		test.Fatalf("preview.After = %+v, does not match PUT result %+v", preview.After, saved)
	}

	var resetPreview struct {
		Before reviewSettings `json:"before"`
		After  reviewSettings `json:"after"`
	}
	must(test, json.Unmarshal(fixture.send(test, "POST", settingsPath+"/preview", `null`, 200, "full"), &resetPreview))
	if resetPreview.After != defaultSettings() {
		test.Fatalf("null preview.After = %+v, want defaults %+v", resetPreview.After, defaultSettings())
	}
}
