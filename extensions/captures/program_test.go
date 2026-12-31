package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// programHub is the hub side of one running program: records in memory, a scripted model and the notify endpoint.
type programHub struct {
	records *memoryRecordHub
	model   *scriptedModel
	kb      *memoryKB

	mu           sync.Mutex
	notices      []ext.NotifyRequest
	capabilities []string
}

func (h *programHub) sent() []ext.NotifyRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.notices)
}

func startProgram(t *testing.T, h *programHub, adjust func(*wire.InitializeParams)) *exttest.Host {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request ext.NotifyRequest
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/notify" || json.NewDecoder(r.Body).Decode(&request) != nil {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		h.mu.Lock()
		h.notices = append(h.notices, request)
		h.mu.Unlock()
		_ = json.NewEncoder(w).Encode(wire.NotifyResult{Sent: true})
	}))
	t.Cleanup(server.Close)
	host := exttest.StartWith(t, manifest, exttest.Serve(t, Program()), func(p *wire.InitializeParams) {
		p.Hub.OwnerRef, p.Hub.InstallationRef = "owner-ref", "installation-ref"
		p.Hub.URL, p.Hub.Token, p.Hub.Locale = server.URL, "pext_test", "en"
		if adjust != nil {
			adjust(p)
		}
	})
	host.Answer("storage.request", func(json.RawMessage) (any, error) { return h.records.StorageRequest(t.Context()) })
	host.Answer("storage.records.get", func(raw json.RawMessage) (any, error) {
		var p wire.RecordsGetParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return h.records.RecordsGet(t.Context(), p)
	})
	host.Answer("storage.records.scan", func(raw json.RawMessage) (any, error) {
		var p wire.RecordsScanParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return h.records.RecordsScan(t.Context(), p)
	})
	host.Answer("storage.records.commit", func(raw json.RawMessage) (any, error) {
		var p wire.RecordsCommitParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return h.records.RecordsCommit(t.Context(), ext.RecordBatch{RequestID: p.RequestID, Guards: p.Guards, Ops: p.Ops})
	})
	host.Answer("model.complete", func(raw json.RawMessage) (any, error) {
		var p wire.ModelCompleteParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return h.model.ModelComplete(t.Context(), p)
	})
	host.Answer("kb.put_doc", func(raw json.RawMessage) (any, error) {
		var p wire.KBPutDocParams
		if err := wire.ValidateJSON("KBPutDocParams", raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return h.kb.KBPutDoc(t.Context(), p)
	})
	host.Answer("hub.context", func(json.RawMessage) (any, error) {
		return wire.HubInfo{Locale: "en", Capabilities: h.capabilities}, nil
	})
	return host
}

func saveNote(t *testing.T, host *exttest.Host, operation, note string) {
	t.Helper()
	var result wire.ActionResult
	err := host.Call("ui.action", wire.UIParams{Contribution: InboxPage, Placement: "extension_page", UIVersion: 6, Locale: "en",
		State: `{"operation":"` + operation + `"}`, Action: actionSave, Values: map[string]string{"note": note}}, &result)
	if err != nil || result.Toast == "" {
		t.Fatalf("save: toast=%q err=%v", result.Toast, err)
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestProgramSortsFilesSendsAndBriefs(t *testing.T) {
	hub := &programHub{records: newMemoryRecordHub(), model: &scriptedModel{answer: plainAnswer}, kb: newMemoryKB(), capabilities: []string{"notify_occurrences"}}
	host := startProgram(t, hub, nil)
	saveNote(t, host, "operation-program-1", "remember oat milk")
	eventually(t, "the notice", func() bool { return len(hub.sent()) == 1 })
	saveNote(t, host, "operation-program-1", "remember oat milk") // a lost reply, sent again

	notice := hub.sent()[0]
	if notice.Body != "Saved to your knowledge base: Buy oat milk" || notice.PushLevel != ext.PushLevelP2 || !strings.HasPrefix(string(notice.OccurrenceKey), "sorted:cap_") {
		t.Fatalf("notice = %+v", notice)
	}
	var facts wire.RoutineFactsResult
	if err := host.Call("routine_facts.collect", wire.RoutineFactsParams{Contribution: routineFactsID, Date: "2026-12-26", Language: "en"}, &facts); err != nil {
		t.Fatal(err)
	}
	if len(facts.Facts) != 0 || len(facts.Sections) != 1 ||
		facts.Sections[0].Body != wordsFor("en").text("brief_window")+"\nBuy oat milk" {
		t.Fatalf("facts = %+v", facts)
	}
	hub.kb.only(t)
	if hub.model.count() != 1 || len(hub.sent()) != 1 {
		t.Fatalf("model calls=%d notices=%d after a replayed save", hub.model.count(), len(hub.sent()))
	}
}

func TestProgramWithoutTheNewGrantsKeepsWorkingAsBefore(t *testing.T) {
	hub := &programHub{records: newMemoryRecordHub(), model: &scriptedModel{answer: plainAnswer}, kb: newMemoryKB(), capabilities: []string{"notify_occurrences"}}
	host := startProgram(t, hub, func(p *wire.InitializeParams) {
		p.Granted.Hub, p.Granted.RoutineFacts = nil, false // what an installation of 0.1.0 agreed to
	})
	saveNote(t, host, "operation-old-grant", "stays as it was")
	time.Sleep(200 * time.Millisecond)
	if hub.model.count() != 0 || len(hub.sent()) != 0 {
		t.Fatalf("model calls=%d notices=%d without consent", hub.model.count(), len(hub.sent()))
	}
	store, err := newHubRecordStore(hub.records, Scope{Owner: "owner-ref", Installation: "installation-ref"})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := store.List(t.Context(), store.scope, Filter{Limit: 10})
	if err != nil || len(rows) != 1 || rows[0].Status != StatusNew || rows[0].Attempts != 0 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
}

func TestProgramSortsButDoesNotSendWithoutTheNotifyGrant(t *testing.T) {
	hub := &programHub{records: newMemoryRecordHub(), model: &scriptedModel{answer: plainAnswer}, kb: newMemoryKB(), capabilities: []string{"notify_occurrences"}}
	host := startProgram(t, hub, func(p *wire.InitializeParams) { p.Granted.Hub = []string{"models"} })
	saveNote(t, host, "operation-no-notify", "sorted quietly")
	eventually(t, "the sort", func() bool { return hub.model.count() == 1 })
	eventually(t, "an empty work index", func() bool {
		hub.records.mu.Lock()
		defer hub.records.mu.Unlock()
		return len(hub.records.rows[recordCollectionPending]) == 0
	})
	if len(hub.sent()) != 0 {
		t.Fatal("sent a notification without consent")
	}
}

// The extension reaches only its own records: it asks for no scope that reads the captures the built-in module keeps, so
// the two never work on the same capture.
func TestManifestAsksOnlyForWhatSortingFilingSendingAndBriefingNeed(t *testing.T) {
	if err := wire.ValidateJSON("Manifest", manifest); err != nil {
		t.Fatal(err)
	}
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	if got := Program().Version; got != m.Version {
		t.Fatalf("manifest version %s, program %s", m.Version, got)
	}
	raw, err := json.Marshal(m.Permissions)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"hub":["models","notify","kb.write"],"routine_facts":true,"storage":{"records":["captures","operations","active","pending","filed"]}}`
	if string(raw) != want {
		t.Fatalf("permissions = %s\nwant %s", raw, want)
	}
	if len(m.Contributes.RoutineFacts) != 1 || m.Contributes.RoutineFacts[0].ID != routineFactsID {
		t.Fatalf("routine facts = %+v", m.Contributes.RoutineFacts)
	}
}
