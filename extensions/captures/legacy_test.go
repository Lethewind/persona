package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

var legacyBaseTime = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

func legacyTestRow(id, clientID, status string, created time.Time) legacyCaptureRow {
	return legacyCaptureRow{
		ID:        id,
		ClientID:  clientID,
		CreatedAt: created,
		UpdatedAt: created.Add(time.Hour),
		Source:    string(SourceWeb),
		Kind:      string(KindText),
		Text:      "note for " + id,
		Status:    status,
	}
}

func catPtr(value string) *string { return &value }

func legacyPageJSON(t *testing.T, page legacyPage) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func decodeLegacyOps(t *testing.T, result legacyResult) map[string]map[string]Capture {
	t.Helper()
	ops := map[string]map[string]Capture{}
	for _, op := range result.Ops {
		data, err := base64.StdEncoding.DecodeString(op.DataB64)
		if err != nil {
			t.Fatalf("decode data for %s/%s: %v", op.Collection, op.Key, err)
		}
		var capture Capture
		if err := json.Unmarshal(data, &capture); err != nil {
			t.Fatalf("decode capture %s/%s: %v", op.Collection, op.Key, err)
		}
		if ops[op.Collection] == nil {
			ops[op.Collection] = map[string]Capture{}
		}
		ops[op.Collection][op.Key] = capture
	}
	return ops
}

func decodeLegacyLinks(t *testing.T, result legacyResult) map[string]operationLink {
	t.Helper()
	links := map[string]operationLink{}
	for _, op := range result.Ops {
		if op.Collection != recordCollectionOperations {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(op.DataB64)
		if err != nil {
			t.Fatal(err)
		}
		var link operationLink
		if err := json.Unmarshal(data, &link); err != nil {
			t.Fatal(err)
		}
		links[op.Key] = link
	}
	return links
}

func requireLegacyFieldError(t *testing.T, err error, field, kind string) {
	t.Helper()
	var fieldErr *legacyFieldError
	if !errors.As(err, &fieldErr) {
		t.Fatalf("err=%v, want *legacyFieldError %s/%s", err, field, kind)
	}
	if fieldErr.Field != field || string(fieldErr.Kind) != kind {
		t.Fatalf("got field=%q kind=%q, want %q/%q (error=%v)", fieldErr.Field, fieldErr.Kind, field, kind, err)
	}
}

func TestLegacyConverterFiveStatesAndPreservedFields(t *testing.T) {
	rows := []legacyCaptureRow{
		legacyTestRow("cap_new", "client-new-0001", "new", legacyBaseTime),
		withAttempts(legacyTestRow("cap_failed", "client-failed-0001", "failed", legacyBaseTime.Add(time.Minute)), 5),
		withSort(legacyTestRow("cap_sorted_manual", "client-sorted-manual", "sorted", legacyBaseTime.Add(2*time.Minute)), `{"title":"Manual","action":"keep","auto_file":false}`),
		withAttempts(withSort(legacyTestRow("cap_sorted_auto", "client-sorted-auto00", "sorted", legacyBaseTime.Add(3*time.Minute)), `{"title":"Auto","track":"work","action":"research","confidence":0.95,"auto_file":true}`), 3),
		withAttempts(withSort(legacyTestRow("cap_filed", "client-filed-00001", "filed", legacyBaseTime.Add(4*time.Minute)),
			`{"title":"Filed","track":"home","auto_file":true}`), 3),
		legacyTestRow("cap_dismissed", "client-dismissed-01", "dismissed", legacyBaseTime.Add(5*time.Minute)),
	}
	rows[4].FiledTo = json.RawMessage(`{"kind":"space_file","track":"home","ref":"inbox/2026-12-20-cap_filed.md"}`)
	result, err := ConvertLegacyPage(legacyPageJSON(t, legacyPage{Captures: rows}))
	if err != nil {
		t.Fatal(err)
	}
	if result.Version != legacyFormatVersion || result.Summary.Total != 6 {
		t.Fatalf("summary=%+v", result.Summary)
	}
	ops := decodeLegacyOps(t, result)
	wantCollections := map[string][]string{
		recordCollectionCaptures:   {"cap_new", "cap_failed", "cap_sorted_manual", "cap_sorted_auto", "cap_filed", "cap_dismissed"},
		recordCollectionOperations: {"client-new-0001", "client-failed-0001", "client-sorted-manual", "client-sorted-auto00", "client-filed-00001", "client-dismissed-01"},
		recordCollectionActive:     {"cap_new", "cap_failed", "cap_sorted_manual", "cap_sorted_auto"},
		recordCollectionPending:    {"cap_new"},
		recordCollectionFiled:      {"cap_filed"},
	}
	for collection, keys := range wantCollections {
		if len(ops[collection]) != len(keys) {
			t.Fatalf("%s has %d keys %v, want %v", collection, len(ops[collection]), ops[collection], keys)
		}
		for _, key := range keys {
			if _, ok := ops[collection][key]; !ok {
				t.Fatalf("%s missing %s", collection, key)
			}
		}
	}
	if _, ok := ops[recordCollectionActive]["cap_filed"]; ok {
		t.Fatal("filed row stayed in active")
	}
	if _, ok := ops[recordCollectionPending]["cap_failed"]; ok {
		t.Fatal("failed row entered pending")
	}
	if _, ok := ops[recordCollectionPending]["cap_sorted_auto"]; ok {
		t.Fatal("sorted row was re-queued for sorting")
	}

	newRow := ops[recordCollectionCaptures]["cap_new"]
	if newRow.ClientOperationID != "client-new-0001" || newRow.CreatedAt != legacyBaseTime ||
		!newRow.UpdatedAt.Equal(legacyBaseTime.Add(time.Hour)) || newRow.Source != SourceWeb || newRow.Kind != KindText ||
		newRow.Text != "note for cap_new" || newRow.Status != StatusNew || newRow.Notice != nil {
		t.Fatalf("new row not preserved: %+v", newRow)
	}
	if pending, ok := ops[recordCollectionPending]["cap_new"]; !ok || pending.Attempts != 0 {
		t.Fatalf("pending new row = %+v", pending)
	}

	failed := ops[recordCollectionCaptures]["cap_failed"]
	if failed.Attempts != 5 || failed.Status != StatusFailed {
		t.Fatalf("failed attempts reset: %+v", failed)
	}

	manual := ops[recordCollectionCaptures]["cap_sorted_manual"]
	if manual.Classification.AutoFile == nil || *manual.Classification.AutoFile {
		t.Fatalf("builtin sorted missing auto_file must become explicit false: %+v", manual.Classification.AutoFile)
	}
	if manual.FileAttempts != 0 {
		t.Fatalf("manual sorted row carried file attempts: %d", manual.FileAttempts)
	}

	auto := ops[recordCollectionCaptures]["cap_sorted_auto"]
	if auto.Classification.AutoFile == nil || !*auto.Classification.AutoFile {
		t.Fatalf("auto file flag lost: %+v", auto.Classification.AutoFile)
	}
	if auto.FileAttempts != 3 {
		t.Fatalf("auto file attempts = %d, want carried 3", auto.FileAttempts)
	}
	if auto.Classification.Title != "Auto" || auto.Classification.Track != "work" ||
		auto.Classification.Action != "research" || auto.Classification.Confidence != 0.95 {
		t.Fatalf("classification fields lost: %+v", auto.Classification)
	}

	filed := ops[recordCollectionCaptures]["cap_filed"]
	if filed.FiledTo == nil || filed.FiledTo.Track != "home" ||
		filed.FiledTo.Ref != "inbox/2026-12-20-cap_filed.md" {
		t.Fatalf("filed ref/track not preserved: %+v", filed.FiledTo)
	}
	filedIndex := ops[recordCollectionFiled]["cap_filed"]
	if filedIndex.FiledTo == nil || filedIndex.UpdatedAt != filed.UpdatedAt {
		t.Fatalf("filed index row wrong: %+v", filedIndex)
	}

	dismissed := ops[recordCollectionCaptures]["cap_dismissed"]
	if dismissed.FiledTo != nil || dismissed.Status != StatusDismissed || dismissed.Notice != nil {
		t.Fatalf("dismissed row must keep only body and receipt: %+v", dismissed)
	}

	links := decodeLegacyLinks(t, result)
	if links["client-filed-00001"].CaptureID != "cap_filed" ||
		links["client-dismissed-01"].CaptureID != "cap_dismissed" {
		t.Fatalf("operation links wrong: %+v", links)
	}

	rawOps := map[string]map[string]LegacyWireOp{}
	for _, op := range result.Ops {
		if rawOps[op.Collection] == nil {
			rawOps[op.Collection] = map[string]LegacyWireOp{}
		}
		rawOps[op.Collection][op.Key] = op
	}
	updatedKey := base64.StdEncoding.EncodeToString(captureSortKey(legacyBaseTime.Add(4*time.Minute + time.Hour)))
	if got := rawOps[recordCollectionFiled]["cap_filed"].SortKeyB64; got != updatedKey {
		t.Fatalf("filed sort key = %s, want updated %s", got, updatedKey)
	}
	if got := rawOps[recordCollectionActive]["cap_failed"].SortKeyB64; got !=
		base64.StdEncoding.EncodeToString(captureSortKey(legacyBaseTime.Add(time.Minute))) {
		t.Fatalf("active sort key not created_at: %s", got)
	}
}

// The real legacy column is jsonb NOT NULL DEFAULT '{}' on every row. An empty object is the normal absent filed_to
// representation for non-filed states and must be accepted; a non-empty target contradicts the status.
func TestLegacyConverterAcceptsEmptyFiledToObject(t *testing.T) {
	for _, status := range []Status{StatusNew, StatusFailed, StatusSorted, StatusDismissed} {
		row := legacyTestRow("cap_empty_"+string(status), "client-empty-"+string(status), string(status), legacyBaseTime)
		row.FiledTo = json.RawMessage(`{}`)
		if status == StatusSorted {
			row.Sort = json.RawMessage(`{"title":"Manual","action":"keep"}`)
		}
		result, err := ConvertLegacyPage(legacyPageJSON(t, legacyPage{Captures: []legacyCaptureRow{row}}))
		if err != nil {
			t.Fatalf("%s with {} filed_to rejected: %v", status, err)
		}
		got := decodeLegacyOps(t, result)[recordCollectionCaptures][row.ID]
		if got.FiledTo != nil {
			t.Fatalf("%s accepted a target from an empty object: %+v", status, got.FiledTo)
		}
	}

	row := legacyTestRow("cap_nonempty", "client-nonempty-001", "new", legacyBaseTime)
	row.FiledTo = json.RawMessage(`{"kind":"space_file","ref":"inbox/x.md"}`)
	_, err := ConvertLegacyPage(legacyPageJSON(t, legacyPage{Captures: []legacyCaptureRow{row}}))
	requireLegacyFieldError(t, err, "captures[0].filed_to", string(legacyInvalidValue))
}

// An unmatched space produces a valid manual classification with no track and no auto_file: the omitted flag must
// become an explicit false rather than being inferred from the market default.
func TestLegacyConverterAllowsSpaceLessManualClassification(t *testing.T) {
	row := legacyTestRow("cap_manual", "client-manual-0001", "sorted", legacyBaseTime)
	row.Sort = json.RawMessage(`{"title":"Manual","action":"keep"}`)
	result, err := ConvertLegacyPage(legacyPageJSON(t, legacyPage{Captures: []legacyCaptureRow{row}}))
	if err != nil {
		t.Fatal(err)
	}
	got := decodeLegacyOps(t, result)[recordCollectionCaptures]["cap_manual"]
	if got.Classification.Track != "" || got.Classification.Title != "Manual" || got.Classification.Action != "keep" {
		t.Fatalf("manual classification fields lost: %+v", got.Classification)
	}
	if got.Classification.AutoFile == nil || *got.Classification.AutoFile {
		t.Fatalf("omitted auto_file must become explicit false: %+v", got.Classification.AutoFile)
	}
	if got.FileAttempts != 0 {
		t.Fatalf("manual row filed attempts=%d", got.FileAttempts)
	}
}

func withAttempts(row legacyCaptureRow, attempts int) legacyCaptureRow {
	row.Attempts = attempts
	return row
}

func withSort(row legacyCaptureRow, sort string) legacyCaptureRow {
	row.Sort = json.RawMessage(sort)
	return row
}

func TestLegacyConverterCategoriesTagsDefaultsAndRemoval(t *testing.T) {
	row := legacyTestRow("cap_tags", "client-tags-00001", "new", legacyBaseTime)
	row.SpaceHint = "work"
	page := legacyPage{
		Captures: []legacyCaptureRow{row},
		Categories: []legacyCategoryRow{
			{Ref: "cap_tags", Category: catPtr("health"), By: "model", Model: "m"},
			{Ref: "cap_tags", Category: catPtr("finance"), By: "user", RemovedByUser: true},
			{Ref: "cap_tags", Category: catPtr(""), By: "model"},
		},
		Spaces: []legacySpaceDefaults{{Slug: "work", DefaultCategories: []string{"finance", "relationships"}}},
	}
	result, err := ConvertLegacyPage(legacyPageJSON(t, page))
	if err != nil {
		t.Fatal(err)
	}
	got := decodeLegacyOps(t, result)[recordCollectionCaptures]["cap_tags"]
	if !got.Classification.Tagged {
		t.Fatal("empty marker row must mean tagged")
	}
	var live, removed []string
	for _, category := range got.Classification.Categories {
		if category.RemovedByUser {
			removed = append(removed, category.Name)
		} else {
			live = append(live, category.Name)
		}
	}
	if len(live) != 2 || live[0] != "health" || live[1] != "relationships" {
		t.Fatalf("live categories = %v, want health + relationships", live)
	}
	if len(removed) != 1 || removed[0] != "finance" {
		t.Fatalf("removed tombstone missing: %v", removed)
	}
}

func TestLegacyConverterCategoryFieldPresence(t *testing.T) {
	base := func(category *string) legacyPage {
		return legacyPage{
			Captures:   []legacyCaptureRow{legacyTestRow("cap_cat", "client-cat-000001", "new", legacyBaseTime)},
			Categories: []legacyCategoryRow{{Ref: "cap_cat", Category: category}},
		}
	}
	// Explicit empty string is the tagged-with-no-category marker.
	result, err := ConvertLegacyPage(legacyPageJSON(t, base(catPtr(""))))
	if err != nil {
		t.Fatalf("explicit empty category rejected: %v", err)
	}
	got := decodeLegacyOps(t, result)[recordCollectionCaptures]["cap_cat"]
	if !got.Classification.Tagged || len(got.VisibleCategories()) != 0 {
		t.Fatal("explicit empty marker must be tagged")
	}
	page := base(catPtr("   "))
	page.Captures = append(page.Captures, legacyTestRow("cap_other", "client-other-001", "new", legacyBaseTime))
	result, err = ConvertLegacyPage(legacyPageJSON(t, page))
	requireLegacyFieldError(t, err, "categories[0].category", string(legacyInvalidValue))
	if len(result.Ops) != 0 {
		t.Fatalf("whitespace category returned %d partial writes", len(result.Ops))
	}
	// Missing key and null are indistinguishable from each other in the DTO and must both reject the page.
	for name, raw := range map[string]string{
		"missing": `{"captures":[{"id":"cap_cat","client_id":"client-cat-000001","created_at":"2026-12-20T10:00:00Z","updated_at":"2026-12-20T11:00:00Z","source":"web","kind":"text","text":"x","status":"new"}],"categories":[{"ref":"cap_cat"}]}`,
		"null":    `{"captures":[{"id":"cap_cat","client_id":"client-cat-000001","created_at":"2026-12-20T10:00:00Z","updated_at":"2026-12-20T11:00:00Z","source":"web","kind":"text","text":"x","status":"new"}],"categories":[{"ref":"cap_cat","category":null}]}`,
	} {
		_, err := ConvertLegacyPage(json.RawMessage(raw))
		requireLegacyFieldError(t, err, "categories[0].category", string(legacyMissingField))
		_ = name
	}
}

func TestLegacyConverterUntaggedAndSpaceDefaultWithoutRows(t *testing.T) {
	row := legacyTestRow("cap_untagged", "client-untagged-1", "new", legacyBaseTime)
	row.SpaceHint = "work"
	page := legacyPage{
		Captures: []legacyCaptureRow{row},
		Spaces:   []legacySpaceDefaults{{Slug: "work", DefaultCategories: []string{"health"}}},
	}
	result, err := ConvertLegacyPage(legacyPageJSON(t, page))
	if err != nil {
		t.Fatal(err)
	}
	got := decodeLegacyOps(t, result)[recordCollectionCaptures]["cap_untagged"]
	if !got.Classification.Tagged || len(got.VisibleCategories()) != 1 ||
		got.VisibleCategories()[0].Name != "health" {
		t.Fatalf("trusted default categories were not merged: %+v", got.Classification)
	}

	plain := legacyTestRow("cap_plain", "client-plain-00001", "new", legacyBaseTime)
	result, err = ConvertLegacyPage(legacyPageJSON(t, legacyPage{Captures: []legacyCaptureRow{plain}}))
	if err != nil {
		t.Fatal(err)
	}
	got = decodeLegacyOps(t, result)[recordCollectionCaptures]["cap_plain"]
	if got.Classification.Tagged || len(got.Classification.Categories) != 0 {
		t.Fatalf("row without tags must be untagged: %+v", got.Classification)
	}
}

func TestLegacyConverterRejectsAmbiguousAndMalformedPages(t *testing.T) {
	valid := func() legacyPage {
		return legacyPage{Captures: []legacyCaptureRow{legacyTestRow("cap_a", "client-a-0000001", "new", legacyBaseTime)}}
	}
	tests := []struct {
		name  string
		page  func() legacyPage
		field string
		kind  legacyErrorKind
	}{
		{"same id different values", func() legacyPage {
			p := valid()
			second := legacyTestRow("cap_a", "client-a-0000001", "new", legacyBaseTime)
			second.Text = "different secret text"
			p.Captures = append(p.Captures, second)
			return p
		}, "captures[1].id", legacyConflict},
		{"same client id different capture ids", func() legacyPage {
			p := valid()
			second := legacyTestRow("cap_b", "client-a-0000001", "new", legacyBaseTime)
			p.Captures = append(p.Captures, second)
			return p
		}, "captures[1].client_id", legacyConflict},
		{"dangling category", func() legacyPage {
			p := valid()
			p.Categories = []legacyCategoryRow{{Ref: "missing", Category: catPtr("health")}}
			return p
		}, "categories[0].ref", legacyDanglingRef},
		{"unknown category", func() legacyPage {
			p := valid()
			p.Categories = []legacyCategoryRow{{Ref: "cap_a", Category: catPtr("medical")}}
			return p
		}, "categories[0].category", legacyInvalidValue},
		{"unknown status", func() legacyPage {
			p := valid()
			p.Captures[0].Status = "deleted"
			return p
		}, "captures[0].status", legacyInvalidValue},
		{"missing client id", func() legacyPage {
			p := valid()
			p.Captures[0].ClientID = ""
			return p
		}, "captures[0].client_id", legacyInvalidValue},
		{"zero timestamp", func() legacyPage {
			p := valid()
			p.Captures[0].CreatedAt = time.Time{}
			return p
		}, "captures[0].created_at", legacyMissingField},
		{"oversized text", func() legacyPage {
			p := valid()
			p.Captures[0].Text = strings.Repeat("x", textMost+1)
			return p
		}, "captures[0].text", legacyTooLarge},
		{"invalid url", func() legacyPage {
			p := valid()
			p.Captures[0].URL = "ftp://example.com"
			return p
		}, "captures[0].url", legacyInvalidValue},
		{"too many rows", func() legacyPage {
			p := legacyPage{}
			for i := range legacyPageMost + 1 {
				p.Captures = append(p.Captures, legacyTestRow("cap_many_"+itoa(i), "client-many-"+itoa(i), "new", legacyBaseTime))
			}
			return p
		}, "captures", legacyTooLarge},
		{"filed without filed_to", func() legacyPage {
			p := valid()
			p.Captures[0].Status = "filed"
			return p
		}, "captures[0].filed_to", legacyMissingField},
		{"filed_to on active row", func() legacyPage {
			p := valid()
			p.Captures[0].FiledTo = json.RawMessage(`{"ref":"inbox/x.md"}`)
			return p
		}, "captures[0].filed_to", legacyInvalidValue},
		{"unknown space default category", func() legacyPage {
			p := valid()
			p.Spaces = []legacySpaceDefaults{{Slug: "work", DefaultCategories: []string{"nope"}}}
			return p
		}, "spaces[0].default_categories", legacyInvalidValue},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := ConvertLegacyPage(legacyPageJSON(t, test.page()))
			requireLegacyFieldError(t, err, test.field, string(test.kind))
		})
	}
}

func TestLegacyConverterRejectsStrictJSONKeys(t *testing.T) {
	base := `{"captures":[{"id":"cap_a","client_id":"client-a-0000001","created_at":"2026-12-20T10:00:00Z","updated_at":"2026-12-20T11:00:00Z","source":"web","kind":"text","text":"hi","status":"new"}],"categories":[]}`
	if _, err := ConvertLegacyPage(json.RawMessage(base)); err != nil {
		t.Fatal(err)
	}
	duplicate := strings.Replace(base, `"status":"new"`, `"status":"new","status":"failed"`, 1)
	_, err := ConvertLegacyPage(json.RawMessage(duplicate))
	requireLegacyFieldError(t, err, "page", string(legacyDuplicateKey))

	caseFoldDup := strings.Replace(base, `"status":"new"`, `"auto_file":false,"AUTO_FILE":true,"status":"new"`, 1)
	_, err = ConvertLegacyPage(json.RawMessage(caseFoldDup))
	requireLegacyFieldError(t, err, "page", string(legacyDuplicateKey))

	alias := strings.Replace(base, `"status":"new"`, `"AUTO_FILE":true,"status":"new"`, 1)
	_, err = ConvertLegacyPage(json.RawMessage(alias))
	requireLegacyFieldError(t, err, "page.auto_file", string(legacyCaseAlias))

	unknown := strings.Replace(base, `"categories":[]`, `"categories":[],"evil_field":"secret"`, 1)
	_, err = ConvertLegacyPage(json.RawMessage(unknown))
	var fieldErr *legacyFieldError
	if !errors.As(err, &fieldErr) || fieldErr.Kind != legacyInvalidJSON {
		t.Fatalf("unknown field err=%v, want stable invalid_json", err)
	}
	if strings.Contains(err.Error(), "evil_field") {
		t.Fatalf("error echoed the unknown field name: %v", err)
	}
}

func TestLegacyConverterErrorsNeverEchoUntrustedValues(t *testing.T) {
	secretURL := "https://evil.example.invalid/token?secret=UNIQUE-URL-SECRET"
	page := legacyPage{
		Captures:   []legacyCaptureRow{legacyTestRow("cap_ref", "client-ref-00001", "new", legacyBaseTime)},
		Categories: []legacyCategoryRow{{Ref: secretURL, Category: catPtr("health")}},
	}
	_, err := ConvertLegacyPage(legacyPageJSON(t, page))
	requireLegacyFieldError(t, err, "categories[0].ref", string(legacyDanglingRef))
	if strings.Contains(err.Error(), "UNIQUE-URL-SECRET") || strings.Contains(err.Error(), "evil.example.invalid") {
		t.Fatalf("dangling ref error echoed the URL: %v", err)
	}

	raw := `{"captures":[{"id":"cap_time","client_id":"client-time-0001","created_at":"not-a-time","updated_at":"2026-12-20T11:00:00Z","source":"web","kind":"text","text":"x","status":"new"}]}`
	_, err = ConvertLegacyPage(json.RawMessage(raw))
	requireLegacyFieldError(t, err, "page", string(legacyInvalidJSON))
	if strings.Contains(err.Error(), "not-a-time") {
		t.Fatalf("time parse error echoed raw value: %v", err)
	}
}

func TestLegacyConverterIsDeterministicAndRedactsSummary(t *testing.T) {
	secret := "UNIQUE-SECRET-legacy-conversion-body"
	row := legacyTestRow("cap_secret", "client-secret-0001", "new", legacyBaseTime)
	row.Text = secret
	page := legacyPage{Captures: []legacyCaptureRow{row}}
	first, err := ConvertLegacyPage(legacyPageJSON(t, page))
	if err != nil {
		t.Fatal(err)
	}
	second, err := ConvertLegacyPage(legacyPageJSON(t, page))
	if err != nil {
		t.Fatal(err)
	}
	if first.Summary.Digest != second.Summary.Digest {
		t.Fatal("digest not deterministic")
	}
	if len(first.Ops) != len(second.Ops) {
		t.Fatal("ops differ")
	}
	for i := range first.Ops {
		if first.Ops[i] != second.Ops[i] {
			t.Fatalf("op %d differs", i)
		}
	}
	summaryRaw, _ := json.Marshal(first.Summary)
	if strings.Contains(string(summaryRaw), secret) {
		t.Fatalf("summary leaked the body: %s", summaryRaw)
	}
}

// TestLegacyOpsMatchOnlineInsertPlan proves the offline and online paths emit the same keys, sort keys and values.
func TestLegacyOpsMatchOnlineInsertPlan(t *testing.T) {
	ctx := t.Context()
	hub := newMemoryRecordHub()
	scope := testRecordScope()
	store, err := newHubRecordStore(hub, scope)
	if err != nil {
		t.Fatal(err)
	}
	created := legacyBaseTime
	capture := Capture{
		ID: CaptureID("cap_plan"), ClientOperationID: OperationID("client-plan-00001"),
		CreatedAt: created, UpdatedAt: created.Add(time.Hour),
		Source: SourceWeb, Kind: KindText, Text: "plan text", Status: StatusFiled,
		FiledTo: &FiledTo{Track: "home", Ref: "inbox/x.md"},
	}
	if _, createdNow, err := store.Insert(ctx, scope, capture); err != nil || !createdNow {
		t.Fatalf("Insert: created=%v err=%v", createdNow, err)
	}

	row := legacyTestRow("cap_plan", "client-plan-00001", "filed", created)
	row.Text = "plan text"
	row.UpdatedAt = created.Add(time.Hour)
	row.FiledTo = json.RawMessage(`{"track":"home","ref":"inbox/x.md"}`)
	result, err := ConvertLegacyPage(legacyPageJSON(t, legacyPage{Captures: []legacyCaptureRow{row}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range result.Ops {
		record, found := hub.rows[op.Collection][op.Key]
		if !found {
			t.Fatalf("online store missing %s/%s", op.Collection, op.Key)
		}
		if record.DataB64 != op.DataB64 {
			t.Fatalf("data mismatch for %s/%s", op.Collection, op.Key)
		}
		if record.SortKeyB64 != op.SortKeyB64 {
			t.Fatalf("sort key mismatch for %s/%s", op.Collection, op.Key)
		}
	}

	replayed, createdNow, err := store.Insert(ctx, scope, capture)
	if err != nil || createdNow || replayed.ID != capture.ID {
		t.Fatalf("replay = %+v created=%v err=%v", replayed, createdNow, err)
	}
}

func TestMigrationNamespaceHandlerTokenAndMethods(t *testing.T) {
	svc := migrationService{context: legacyMigrationContext{Token: "secret-token", Installation: "inst-1"}}
	page := legacyPage{Captures: []legacyCaptureRow{legacyTestRow("cap_h", "client-h-0000001", "new", legacyBaseTime)}}
	rows := legacyPageJSON(t, page)

	call := func(token, domain string, version int, rawRows json.RawMessage, method string) (any, error) {
		params, _ := json.Marshal(legacyConvertRequest{Version: version, Domain: domain, Token: token, Rows: rawRows})
		return svc.handle(t.Context(), method, params)
	}

	result, err := call("secret-token", legacyMigrationDomain, legacyFormatVersion, rows, legacyMigrationMethod)
	if err != nil {
		t.Fatal(err)
	}
	if converted, ok := result.(legacyResult); !ok || converted.Summary.Total != 1 || len(converted.Ops) == 0 {
		t.Fatalf("result=%+v", result)
	}
	if _, err := call("wrong", legacyMigrationDomain, 1, rows, legacyMigrationMethod); err == nil {
		t.Fatal("wrong token accepted")
	}
	if _, err := call("secret-token", "other", 1, rows, legacyMigrationMethod); err == nil {
		t.Fatal("unknown domain accepted")
	}
	if _, err := call("secret-token", legacyMigrationDomain, 99, rows, legacyMigrationMethod); err == nil {
		t.Fatal("wrong version accepted")
	}
	if _, err := call("secret-token", legacyMigrationDomain, 1, rows, "delete"); err == nil {
		t.Fatal("unknown method accepted")
	}

	init := &ext.Init{}
	init.Raw = json.RawMessage(`{"migration_context":{"token":"abc","installation":"inst"}}`)
	ctx, ok := legacyMigrationContextFromInit(init)
	if !ok || ctx.Token != "abc" {
		t.Fatalf("context=%+v ok=%v", ctx, ok)
	}
	if _, ok := legacyMigrationContextFromInit(&ext.Init{}); ok {
		t.Fatal("empty init accepted a migration context")
	}
	if !legacyMigrationProcess([]string{"--captures-legacy-migration"}) {
		t.Fatal("migration argv not recognized")
	}
	if legacyMigrationProcess([]string{"--other"}) {
		t.Fatal("ordinary argv treated as migration")
	}
}

func TestMigrationProgramModeIsolationAndPresenceRejection(t *testing.T) {
	program := migrationProgram()
	if program.Namespaces[legacyMigrationNS] == nil {
		t.Fatal("converter namespace missing")
	}
	if program.UI != nil || program.Shortcuts != nil || program.RoutineFacts != nil {
		t.Fatal("migration program exposes runtime contributions")
	}
	init := &ext.Init{}
	init.Raw = json.RawMessage(`{"migration_context":{"token":"t"}}`)
	if _, err := program.Init(context.Background(), init, nil); err != nil {
		t.Fatal(err)
	}

	normal := programWithService(nil)
	for _, raw := range []string{
		`{"migration_context":{}}`,
		`{"migration_context":{"token":""}}`,
		`{"migration_context":"wrong-type"}`,
		`{"migration_context":null}`,
	} {
		normalInit := &ext.Init{}
		normalInit.Raw = json.RawMessage(raw)
		if !legacyMigrationContextPresent(normalInit) {
			t.Fatalf("presence not detected for %s", raw)
		}
		if _, err := normal.Init(context.Background(), normalInit, nil); err == nil {
			t.Fatalf("ordinary Init accepted %s", raw)
		}
	}
	if legacyMigrationContextPresent(&ext.Init{}) {
		t.Fatal("empty init reported migration context")
	}
}
