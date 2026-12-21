package integration_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
)

type idleCompactView struct {
	Enabled bool `json:"idle_auto_compact"`
	Minutes int  `json:"idle_auto_compact_minutes"`
	Tokens  int  `json:"idle_auto_compact_tokens"`
}

func TestIdleCompactSettingsDefaultsAndView(t *testing.T) {
	hub := newBatchTestHub("en", false)
	s := newBatchService(t, hub, &platformtest.MemStore{})
	rec := assistantHTTPRequest(t, s, http.MethodGet, "/api/v1/assistant", "assistant", "full", "")
	var view idleCompactView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || !view.Enabled || view.Minutes != 30 || view.Tokens != 300000 {
		t.Fatalf("effective defaults in API view: %d %+v", rec.Code, view)
	}
}

func TestIdleCompactSettingsPutValidationAndPersistence(t *testing.T) {
	hub := newBatchTestHub("en", false)
	s := newBatchService(t, hub, &platformtest.MemStore{})
	put := func(body string) int {
		t.Helper()
		rec := assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", body)
		return rec.Code
	}
	for _, body := range []string{
		`{"idle_auto_compact":"false"}`,
		`{"idle_auto_compact_minutes":0}`, `{"idle_auto_compact_minutes":1441}`,
		`{"idle_auto_compact_minutes":2.5}`, `{"idle_auto_compact_tokens":9999}`,
		`{"idle_auto_compact_tokens":10000001}`, `{"idle_auto_compact_tokens":"300000"}`,
	} {
		if code := put(body); code != http.StatusBadRequest {
			t.Fatalf("invalid PUT %s: %d", body, code)
		}
	}
	if code := put(`{"idle_auto_compact":false,"idle_auto_compact_minutes":45,"idle_auto_compact_tokens":450000}`); code != http.StatusOK {
		t.Fatalf("valid PUT: %d", code)
	}
	get := func() idleCompactView {
		t.Helper()
		rec := assistantHTTPRequest(t, s, http.MethodGet, "/api/v1/assistant", "assistant", "full", "")
		var view idleCompactView
		if rec.Code != http.StatusOK {
			t.Fatalf("GET after PUT: %d %s", rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	if got := get(); got.Enabled || got.Minutes != 45 || got.Tokens != 450000 {
		t.Fatalf("PUT did not persist all three settings: %+v", got)
	}
	if code := put(`{"notes":"unrelated setting"}`); code != http.StatusOK {
		t.Fatalf("partial PUT failed: %d", code)
	}
	if got := get(); got.Enabled || got.Minutes != 45 || got.Tokens != 450000 {
		t.Fatalf("partial PUT reset idle compaction settings: %+v", got)
	}
}

type mainLeadsOnlyView struct {
	MainLeadsOnly bool `json:"idle_auto_compact_main_leads_only"`
}

func TestIdleCompactMainLeadsOnlyDefaultAndPut(t *testing.T) {
	hub := newBatchTestHub("en", false)
	s := newBatchService(t, hub, &platformtest.MemStore{})
	get := func() mainLeadsOnlyView {
		t.Helper()
		rec := assistantHTTPRequest(t, s, http.MethodGet, "/api/v1/assistant", "assistant", "full", "")
		var v mainLeadsOnlyView
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("GET: %d", rec.Code)
		}
		return v
	}
	if got := get(); got.MainLeadsOnly {
		t.Fatal("main/leads-only must default off")
	}
	put := func(body string) int {
		t.Helper()
		rec := assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", body)
		return rec.Code
	}
	if code := put(`{"idle_auto_compact_main_leads_only":true}`); code != http.StatusOK {
		t.Fatalf("enable PUT: %d", code)
	}
	if got := get(); !got.MainLeadsOnly {
		t.Fatal("enable was not persisted into the view")
	}
	if code := put(`{"idle_auto_compact_main_leads_only":false}`); code != http.StatusOK {
		t.Fatalf("disable PUT: %d", code)
	}
	if got := get(); got.MainLeadsOnly {
		t.Fatal("disable was not persisted into the view")
	}
}
