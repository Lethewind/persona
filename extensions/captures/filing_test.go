package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// memoryKB answers kb.put_doc as the knowledge base does for one extension's own documents: a guard that does not match
// the stored revision is a conflict, before the content is compared.
type memoryKB struct {
	mu        sync.Mutex
	docs      map[wire.KBDocID]wire.KBPutDocParams
	revisions map[wire.KBDocID]int64
	calls     int
	err       error // answered instead of writing
	loseReply bool  // the next write is stored, but its reply is lost
}

func newMemoryKB() *memoryKB {
	return &memoryKB{docs: map[wire.KBDocID]wire.KBPutDocParams{}, revisions: map[wire.KBDocID]int64{}}
}

func (k *memoryKB) KBPutDoc(_ context.Context, p wire.KBPutDocParams) (wire.KBPutDocResult, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls++
	if k.err != nil {
		return wire.KBPutDocResult{}, k.err
	}
	if p.ExpectedRevision != nil && *p.ExpectedRevision != k.revisions[p.ID] {
		return wire.KBPutDocResult{}, &ext.Error{Code: wire.KBErrorCodeConflict, Message: "document revision conflict"}
	}
	k.docs[p.ID] = p
	k.revisions[p.ID]++
	if k.loseReply {
		k.loseReply = false
		return wire.KBPutDocResult{}, errors.New("reply lost after the write")
	}
	return wire.KBPutDocResult{ID: p.ID, Revision: k.revisions[p.ID], Created: k.revisions[p.ID] == 1}, nil
}

func (k *memoryKB) count() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.calls
}

func (k *memoryKB) stored() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.docs)
}

// only is the single document there must be, written exactly once.
func (k *memoryKB) only(t *testing.T) wire.KBPutDocParams {
	t.Helper()
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.docs) != 1 {
		t.Fatalf("%d documents, want 1: %+v", len(k.docs), k.docs)
	}
	for id, doc := range k.docs {
		if k.revisions[id] != 1 {
			t.Fatalf("document %s was written %d times", id, k.revisions[id])
		}
		return doc
	}
	return wire.KBPutDocParams{}
}

func runRound(t *testing.T, service *Service) {
	t.Helper()
	if _, err := service.ClassifyPending(t.Context(), sortBatchMost); err != nil {
		t.Fatal(err)
	}
	if _, err := service.FilePending(t.Context(), sortBatchMost); err != nil {
		t.Fatal(err)
	}
	if _, err := service.DeliverNotices(t.Context(), sortBatchMost); err != nil {
		t.Fatal(err)
	}
}

func TestASortedCaptureBecomesOneDocument(t *testing.T) {
	kb, notifier := newMemoryKB(), &recordingNotifier{}
	model := &scriptedModel{answer: plainAnswer}
	hub := newMemoryRecordHub()
	var service *Service
	var store *hubRecordStore
	for range 3 { // each round is a new process, sent the same save again
		service, store = newRecordService(t, hub, WithClassifier(newModelClassifier(model)),
			WithFiler(&kbFiler{kb: kb, locale: "en"}), WithNotifier(notifier))
		input := validCreate("operation-file-once", "remember oat milk\n\nthe *blue* carton")
		input.URL, input.SpaceHint = "https://example.com/milk", "home"
		if _, err := service.Create(t.Context(), input); err != nil {
			t.Fatal(err)
		}
		runRound(t, service)
	}
	row := storedCapture(t, store, "operation-file-once")
	doc := kb.only(t)
	// The package has no trusted space-default source in production: an empty model category answer for a hinted
	// space stays sensitive until the Manager composes verified defaults.
	if doc.ID != wire.KBDocID("captures-"+string(row.ID)) || doc.Title != "Buy oat milk" || !doc.At.Equal(row.CreatedAt) ||
		!doc.Sensitive || doc.Category != "" {
		t.Fatalf("document = %+v", doc)
	}
	if want := "remember oat milk\n\nthe *blue* carton\n\nhttps://example.com/milk\n\nSpace: home"; doc.Body != want {
		t.Fatalf("body = %q\nwant %q", doc.Body, want)
	}
	if row.Status != StatusFiled || row.FiledTo == nil || row.FiledTo.Ref != "docs/"+string(doc.ID) {
		t.Fatalf("row = %+v, want filed", row)
	}
	if kb.count() != 1 || model.count() != 1 || notifier.count() != 1 {
		t.Fatalf("kb=%d model=%d notices=%d, want one of each", kb.count(), model.count(), notifier.count())
	}
	if len(hub.rows[recordCollectionActive]) != 0 || len(hub.rows[recordCollectionPending]) != 0 || len(hub.rows[recordCollectionFiled]) != 1 {
		t.Fatalf("indexes: active=%d pending=%d filed=%d", len(hub.rows[recordCollectionActive]),
			len(hub.rows[recordCollectionPending]), len(hub.rows[recordCollectionFiled]))
	}
	indexed, err := decodeCapture(hub.rows[recordCollectionFiled][string(row.ID)])
	if err != nil || indexed.Notice != nil {
		t.Fatalf("filed index = %+v, %v; want the row as it is now", indexed, err)
	}
	brief, err := service.Brief(t.Context(), testCurrentTime.Add(-briefWindow))
	if err != nil || brief.Waiting != 0 || brief.Sensitive != 1 || len(brief.Entries) != 0 {
		t.Fatalf("brief = %+v, %v", brief, err)
	}
}

func TestALostReplyStillLeavesOneDocument(t *testing.T) {
	t.Run("of the document write", func(t *testing.T) {
		kb := newMemoryKB()
		kb.loseReply = true
		hub := newMemoryRecordHub()
		options := []Option{WithClassifier(newModelClassifier(&scriptedModel{answer: plainAnswer})), WithFiler(&kbFiler{kb: kb, locale: "en"})}
		service, store := newRecordService(t, hub, options...)
		if _, err := service.Create(t.Context(), validCreate("operation-lost-doc", "oat milk")); err != nil {
			t.Fatal(err)
		}
		runRound(t, service)
		if row := storedCapture(t, store, "operation-lost-doc"); row.Status != StatusSorted {
			t.Fatalf("row = %+v, filed without knowing that the document is there", row)
		}
		service, store = newRecordService(t, hub, options...)
		runRound(t, service)
		kb.only(t)
		if row := storedCapture(t, store, "operation-lost-doc"); row.Status != StatusFiled {
			t.Fatalf("row = %+v, want filed", row)
		}
	})
	t.Run("of the status change", func(t *testing.T) {
		kb := newMemoryKB()
		hub := &lostReplyHub{memoryRecordHub: newMemoryRecordHub()}
		service, store := newRecordService(t, hub, WithClassifier(newModelClassifier(&scriptedModel{answer: plainAnswer})),
			WithFiler(&kbFiler{kb: kb, locale: "en"}))
		if _, err := service.Create(t.Context(), validCreate("operation-lost-filed", "oat milk")); err != nil {
			t.Fatal(err)
		}
		if _, err := service.ClassifyPending(t.Context(), sortBatchMost); err != nil {
			t.Fatal(err)
		}
		hub.loseNext = true
		if _, err := service.FilePending(t.Context(), sortBatchMost); err == nil {
			t.Fatal("a lost commit reply was reported as success")
		}
		runRound(t, service)
		kb.only(t)
		if row := storedCapture(t, store, "operation-lost-filed"); row.Status != StatusFiled {
			t.Fatalf("row = %+v, want filed", row)
		}
	})
}

func TestTheOwnersEditOrDeletionStands(t *testing.T) {
	kb := newMemoryKB()
	kb.loseReply = true
	service, store := newRecordService(t, newMemoryRecordHub(),
		WithClassifier(newModelClassifier(&scriptedModel{answer: plainAnswer})), WithFiler(&kbFiler{kb: kb, locale: "en"}))
	if _, err := service.Create(t.Context(), validCreate("operation-owner-edit", "oat milk")); err != nil {
		t.Fatal(err)
	}
	runRound(t, service)
	id := wire.KBDocID("captures-" + string(storedCapture(t, store, "operation-owner-edit").ID))
	edited := kb.docs[id]
	edited.Body = "the owner's own words"
	kb.docs[id], kb.revisions[id] = edited, 2

	runRound(t, service)
	if row := storedCapture(t, store, "operation-owner-edit"); row.Status != StatusFiled || kb.docs[id].Body != edited.Body || kb.revisions[id] != 2 {
		t.Fatalf("row = %+v, document = %+v; want filed and the edit kept", row, kb.docs[id])
	}
	delete(kb.docs, id)
	delete(kb.revisions, id)
	runRound(t, service)
	if len(kb.docs) != 0 {
		t.Fatalf("a document the owner deleted came back: %+v", kb.docs)
	}
}

func TestASensitiveCaptureBecomesASensitiveDocument(t *testing.T) {
	for _, test := range []struct{ name, categories, category string }{
		{"one category", `["health"]`, "health"},
		// One category of several would open the document to a reader allowed only that one.
		{"several categories", `["finance","health"]`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			kb := newMemoryKB()
			model := &scriptedModel{answer: `{"action":"keep","title":"secret title","deep":false,"categories":` + test.categories + `}`}
			service, store := newRecordService(t, newMemoryRecordHub(), WithClassifier(newModelClassifier(model)),
				WithFiler(&kbFiler{kb: kb, locale: "en"}))
			if _, err := service.Create(t.Context(), validCreate("operation-sensitive", "secret body")); err != nil {
				t.Fatal(err)
			}
			runRound(t, service)
			if doc := kb.only(t); !doc.Sensitive || doc.Category != test.category || doc.Title != "secret title" || doc.Body != "secret body" {
				t.Fatalf("document = %+v, want sensitive with category %q", doc, test.category)
			}
			row := storedCapture(t, store, "operation-sensitive")
			for _, locale := range []string{"en", "zh-Hans", "ja"} {
				if _, body := noticeText(row, locale); body != wordsFor(locale).count("notice_filed_private", 1) {
					t.Fatalf("%s: notice = %q, want only a count", locale, body)
				}
				facts, err := service.RoutineFacts(t.Context(), wire.RoutineFactsParams{Contribution: routineFactsID, Language: locale})
				if err != nil || len(facts.Sections) != 0 || !slices.Equal(facts.Facts, []string{wordsFor(locale).count("brief_count", 1)}) {
					t.Fatalf("%s: facts = %+v, %v; want only a count", locale, facts, err)
				}
			}
		})
	}
}

func TestAFiledNoticeSaysWhereTheCaptureIs(t *testing.T) {
	filed := Capture{Status: StatusFiled, Classification: taggedClassification()}
	for locale, want := range map[string]string{
		"en": "Saved to your knowledge base: title", "zh-Hans": "已存到知识库：title", "ja": "ナレッジベースに保存しました：title",
	} {
		if _, body := noticeText(filed, locale); body != want {
			t.Fatalf("%s: notice = %q, want %q", locale, body, want)
		}
	}
}

func TestAnUnavailableKnowledgeBaseIsNotATry(t *testing.T) {
	for _, test := range []struct {
		name  string
		err   error
		tries int
	}{
		{"consent withdrawn", &ext.Error{Code: wire.ErrorCodePermissionDenied, Data: json.RawMessage(`{"scope":"kb.write"}`)}, 0},
		{"assistant away", &ext.Error{Code: wire.KBErrorCodeAssistantOffline}, 0},
		{"not open yet", &ext.Error{Code: wire.KBErrorCodeKbUnavailable}, 0},
		{"read-only", &ext.Error{Code: "kb_read_only"}, 0},
		{"switched off", &ext.Error{Code: "kb_disabled"}, 0},
		{"connection closed", ext.ErrClosed, 0},
		{"another writer's document", &ext.Error{Code: wire.ErrorCodePermissionDenied}, 1},
		{"refused", &ext.Error{Code: wire.KBErrorCodeInvalidParams}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			kb, notifier := newMemoryKB(), &recordingNotifier{}
			kb.err = test.err
			service, store := newRecordService(t, newMemoryRecordHub(), WithClassifier(newModelClassifier(&scriptedModel{answer: plainAnswer})),
				WithFiler(&kbFiler{kb: kb, locale: "en"}), WithNotifier(notifier))
			operations := []string{"operation-kb-away-1", "operation-kb-away-2"}
			for _, operation := range operations {
				if _, err := service.Create(t.Context(), validCreate(operation, "waits")); err != nil {
					t.Fatal(err)
				}
			}
			runRound(t, service)
			for _, operation := range operations {
				if row := storedCapture(t, store, operation); row.Status != StatusSorted || row.FileAttempts != test.tries {
					t.Fatalf("row = %+v, want sorted with %d tries", row, test.tries)
				}
			}
			if test.tries == 0 && kb.count() != 1 {
				t.Fatalf("asked an unavailable knowledge base %d times in one round", kb.count())
			}
			if active, err := service.Active(t.Context()); err != nil || active.Sorted != 2 {
				t.Fatalf("active = %+v, %v; want both still in the list", active, err)
			}
			kb.err = nil
			runRound(t, service)
			if len(kb.docs) != 2 || notifier.count() != 2 {
				t.Fatalf("documents=%d notices=%d once it is back, want two of each", len(kb.docs), notifier.count())
			}
		})
	}
}

func TestAFailingWriteIsTriedFiveTimesThenLeftInTheList(t *testing.T) {
	kb, notifier := newMemoryKB(), &recordingNotifier{}
	kb.err = errors.New("disk is full")
	hub := newMemoryRecordHub()
	options := []Option{WithClassifier(newModelClassifier(&scriptedModel{answer: plainAnswer})),
		WithFiler(&kbFiler{kb: kb, locale: "en"}), WithNotifier(notifier)}
	service, store := newRecordService(t, hub, options...)
	if _, err := service.Create(t.Context(), validCreate("operation-file-fails", "oat milk")); err != nil {
		t.Fatal(err)
	}
	for range maxFileAttempts + 3 {
		service, store = newRecordService(t, hub, options...)
		runRound(t, service)
	}
	row := storedCapture(t, store, "operation-file-fails")
	if kb.count() != maxFileAttempts || row.Status != StatusSorted || row.FileAttempts != maxFileAttempts || notifier.count() != 1 {
		t.Fatalf("writes=%d notices=%d row=%+v", kb.count(), notifier.count(), row)
	}
}

func TestACaptureThatWasNeverSortedIsNotFiled(t *testing.T) {
	kb := newMemoryKB()
	model := &scriptedModel{err: &ext.Error{Code: wire.ModelErrorCodeModelFailed}}
	service, store := newRecordService(t, newMemoryRecordHub(), WithClassifier(newModelClassifier(model)), WithFiler(&kbFiler{kb: kb, locale: "en"}))
	if _, err := service.Create(t.Context(), validCreate("operation-unsorted", "needs the owner")); err != nil {
		t.Fatal(err)
	}
	for range maxSortAttempts + 2 {
		runRound(t, service)
	}
	if row := storedCapture(t, store, "operation-unsorted"); row.Status != StatusFailed || kb.count() != 0 {
		t.Fatalf("row = %+v, writes = %d", row, kb.count())
	}
}

func TestADocumentWithoutASortedTitleUsesTheNote(t *testing.T) {
	kb := newMemoryKB()
	filer := &kbFiler{kb: kb, locale: "en"}
	if _, err := filer.File(t.Context(), Capture{ID: "cap_untitled", Text: "first\nsecond " + strings.Repeat("x", 100), Classification: taggedClassificationTitled("", "health")}); err != nil {
		t.Fatal(err)
	}
	if doc := kb.only(t); !strings.HasPrefix(doc.Title, "first second x") || len([]rune(doc.Title)) > briefTitleMost+1 {
		t.Fatalf("title = %q", doc.Title)
	}
}

func taggedClassificationTitled(title string, categories ...string) Classification {
	out := taggedClassification(categories...)
	out.Title = title
	return out
}

func TestProgramFilesOnlyWithTheKnowledgeBaseGrant(t *testing.T) {
	kb := newMemoryKB()
	hub := &programHub{records: newMemoryRecordHub(), model: &scriptedModel{answer: plainAnswer}, kb: kb, capabilities: []string{"notify_occurrences"}}
	host := startProgram(t, hub, func(p *wire.InitializeParams) { p.Granted.Hub = []string{"models", "notify"} }) // what 0.2.0 was allowed
	saveNote(t, host, "operation-before-consent", "waits for consent")
	eventually(t, "the notice", func() bool { return len(hub.sent()) == 1 })
	if body := hub.sent()[0].Body; body != "Buy oat milk" || kb.count() != 0 {
		t.Fatalf("notice = %q, writes = %d without consent", body, kb.count())
	}
	store, err := newHubRecordStore(hub.records, Scope{Owner: "owner-ref", Installation: "installation-ref"})
	if err != nil {
		t.Fatal(err)
	}
	if row := scopedCapture(t, store, "operation-before-consent"); row.Status != StatusSorted || row.FileAttempts != 0 {
		t.Fatalf("row = %+v, want it waiting in the list", row)
	}

	// The owner agrees: the waiting capture is filed with the next one, and is not announced again.
	host = startProgram(t, hub, nil)
	saveNote(t, host, "operation-after-consent", "filed at once")
	eventually(t, "the second notice", func() bool { return len(hub.sent()) == 2 })
	if body := hub.sent()[1].Body; body != "Saved to your knowledge base: Buy oat milk" {
		t.Fatalf("notice = %q", body)
	}
	for _, operation := range []OperationID{"operation-before-consent", "operation-after-consent"} {
		if row := scopedCapture(t, store, operation); row.Status != StatusFiled {
			t.Fatalf("row = %+v, want filed", row)
		}
	}
	time.Sleep(50 * time.Millisecond)
	if kb.stored() != 2 || len(hub.sent()) != 2 {
		t.Fatalf("documents=%d notices=%d, want two of each", kb.stored(), len(hub.sent()))
	}
}

func scopedCapture(t *testing.T, store *hubRecordStore, operation OperationID) Capture {
	t.Helper()
	row, found, err := store.GetByOperation(t.Context(), store.scope, operation)
	if err != nil || !found {
		t.Fatalf("read %s: found=%v err=%v", operation, found, err)
	}
	return row
}

func sortedImportedCapture(id, op string, autoFile *bool, fileAttempts int) Capture {
	return Capture{
		ID: CaptureID(id), ClientOperationID: OperationID(op),
		CreatedAt: legacyBaseTime, UpdatedAt: legacyBaseTime.Add(time.Hour),
		Source: SourceWeb, Kind: KindText, Text: "imported manual note",
		Status: StatusSorted, FileAttempts: fileAttempts,
		Classification: Classification{Tagged: true, Title: "Imported", AutoFile: autoFile},
	}
}

func TestImportedAutoFileIntentGatesFiling(t *testing.T) {
	tests := []struct {
		name         string
		autoFile     *bool
		fileAttempts int
		wantFiles    int
	}{
		{"builtin manual explicit false stays sorted", boolPointer(false), 0, 0},
		{"market old missing value keeps current filing rule", nil, 0, 1},
		{"explicit true continues filing", boolPointer(true), 0, 1},
		{"carried attempts at cap are not retried", boolPointer(true), maxFileAttempts, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			kb := newMemoryKB()
			hub := newMemoryRecordHub()
			options := []Option{WithFiler(&kbFiler{kb: kb, locale: "en"})}
			service, store := newRecordService(t, hub, options...)
			capture := sortedImportedCapture("cap_auto_"+test.name, "op-auto-"+test.name, test.autoFile, test.fileAttempts)
			if _, _, err := store.Insert(t.Context(), testScope, capture); err != nil {
				t.Fatal(err)
			}
			filed, err := service.FilePending(t.Context(), sortBatchMost)
			if err != nil {
				t.Fatal(err)
			}
			if filed != test.wantFiles || kb.count() != test.wantFiles {
				t.Fatalf("filed=%d kb=%d want %d", filed, kb.count(), test.wantFiles)
			}
			row := storedCapture(t, store, string(capture.ClientOperationID))
			if test.wantFiles == 0 {
				if row.Status != StatusSorted {
					t.Fatalf("manual row moved to %s", row.Status)
				}
			} else if row.Status != StatusFiled {
				t.Fatalf("row status=%s, want filed", row.Status)
			}
		})
	}
}

func TestImportedSensitiveTagsSurviveFirstClassification(t *testing.T) {
	unknown := spaceDefaultsFunc(func(context.Context, string) ([]string, bool, error) {
		return nil, false, nil
	})
	health := Category{Name: "health"}
	removed := Category{Name: "finance", RemovedByUser: true}
	for _, test := range []struct {
		name      string
		hint      string
		defaults  SpaceDefaultCategories
		imported  Category
		modelTags string
		visible   []Category
	}{
		{"retained tag", "", nil, health, `[]`, []Category{health}},
		{"removed tag without a defaults source", "work", nil, removed, `["finance"]`, nil},
		{"removed tag with unknown defaults", "work", unknown, removed, `["finance"]`, nil},
		{"another tag survives removal", "work", unknown, removed, `["finance","health"]`, []Category{health}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			note := legacyTestRow("cap_private", "client-private-001", "new", legacyBaseTime)
			note.Text, note.SpaceHint = "private note", test.hint
			result, err := ConvertLegacyPage(legacyPageJSON(t, legacyPage{
				Captures: []legacyCaptureRow{note},
				Categories: []legacyCategoryRow{{
					Ref: note.ID, Category: catPtr(test.imported.Name), RemovedByUser: test.imported.RemovedByUser,
				}},
			}))
			if err != nil {
				t.Fatal(err)
			}
			// Apply the converter's actual pending and active indexes along with the record and receipt.
			var ops []wire.RecordOperation
			for _, op := range result.Ops {
				ops = append(ops, wire.RecordOperation{
					Op: "put", Collection: op.Collection, Key: op.Key, ExpectedRevision: "0",
					SortKeyB64: &op.SortKeyB64, DataB64: &op.DataB64,
				})
			}

			kb, client := newMemoryKB(), &captureNotifyClient{}
			info := stubRuntimeInfo{info: wire.HubInfo{Locale: "en", Capabilities: []string{capabilityNotifyOccurrences}}}
			model := &scriptedModel{answer: `{"action":"keep","title":"Private title","deep":false,"categories":` + test.modelTags + `}`}
			service, store := newRecordService(t, newMemoryRecordHub(), WithClassifier(newModelClassifier(model)),
				WithSpaceDefaultCategories(test.defaults), WithFiler(&kbFiler{kb: kb, locale: "en"}),
				WithNotifier(&hubNotifier{hub: info, client: client}))
			if err := store.commit(ctx, nil, ops); err != nil {
				t.Fatal(err)
			}
			if active, err := service.Active(ctx); err != nil || active.Sensitive != 1 || len(active.Entries) != 0 {
				t.Errorf("imported note exposed before classification: %+v, %v", active, err)
			}
			if sorted, err := service.ClassifyPending(ctx, 1); err != nil || sorted.Classified != 1 {
				t.Fatalf("first classification = %+v, %v", sorted, err)
			}
			row := storedCapture(t, store, note.ClientID)
			if !row.Sensitive() || row.Classification.Tagged != (len(test.visible) > 0) ||
				!slices.Equal(row.VisibleCategories(), test.visible) || !slices.Contains(row.Classification.Categories, test.imported) {
				t.Errorf("classification = %+v, want sensitive with visible tags %v and original tag retained", row.Classification, test.visible)
			}
			if filed, err := service.FilePending(ctx, 1); err != nil || filed != 1 {
				t.Fatalf("filed = %d, %v", filed, err)
			}
			wantCategory := ""
			if len(test.visible) == 1 {
				wantCategory = test.visible[0].Name
			}
			if doc := kb.only(t); !doc.Sensitive || doc.Title != "Private title" || doc.Category != wantCategory {
				t.Errorf("private document = %+v", doc)
			}
			if sent, err := service.DeliverNotices(ctx, 1); err != nil || sent != 1 {
				t.Fatalf("notices = %d, %v", sent, err)
			}
			words := wordsFor("en")
			if len(client.reqs) != 1 || client.reqs[0].Title != words.text("title") ||
				client.reqs[0].Body != words.count("notice_filed_private", 1) {
				t.Errorf("want one count-only notification, got %+v", client.reqs)
			}
			brief, err := service.Brief(ctx, testCurrentTime.Add(-briefWindow))
			if err != nil || brief.Sensitive != 1 || len(brief.Entries) != 0 ||
				!slices.Equal(BriefLines(brief, "en"), []string{words.count("brief_count", 1)}) {
				t.Errorf("want a count-only brief, got %+v, %v", brief, err)
			}
		})
	}
}

func TestSpaceDefaultsUnknownKeepsSensitiveAfterClassification(t *testing.T) {
	for _, test := range []struct {
		name     string
		known    bool
		defaults []string
		visible  []Category
	}{
		{"unknown", false, nil, nil},
		{"confirmed empty", true, nil, nil},
		{"confirmed category", true, []string{"finance"}, []Category{{Name: "finance"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			row := testRecordCapture("cap_space", "client-space-001", legacyBaseTime)
			row.SpaceHint = "work"
			store := newFixtureStore()
			store.put(testScope, row)
			defaults := spaceDefaultsFunc(func(_ context.Context, slug string) ([]string, bool, error) {
				if slug != row.SpaceHint {
					t.Fatalf("unexpected space %q", slug)
				}
				return test.defaults, test.known, nil
			})
			service := newTestService(t, store, WithClassifier(newModelClassifier(&scriptedModel{answer: plainAnswer})),
				WithSpaceDefaultCategories(defaults))
			if _, err := service.ClassifyPending(t.Context(), 1); err != nil {
				t.Fatal(err)
			}
			got, ok := store.get(testScope, row.ID)
			if !ok || got.Classification.Tagged != test.known || !slices.Equal(got.VisibleCategories(), test.visible) ||
				got.Sensitive() != (!test.known || len(test.visible) > 0) {
				t.Fatalf("unexpected classification: %+v", got.Classification)
			}
		})
	}
}

type spaceDefaultsFunc func(context.Context, string) ([]string, bool, error)

func (f spaceDefaultsFunc) DefaultCategories(ctx context.Context, slug string) ([]string, bool, error) {
	return f(ctx, slug)
}
