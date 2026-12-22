//go:build !hub_shard || hub_update

package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

// hubLayerOf is the hub item of a view, as the wire carries it.
func hubLayerOf(t *testing.T, v updateView) map[string]any {
	t.Helper()
	if v.Layers == nil {
		t.Fatal("the view has no layers")
	}
	b, err := json.Marshal(v.Layers)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	for _, it := range doc.Items {
		if it["layer"] == "hub" {
			return it
		}
	}
	t.Fatalf("no hub item in %s", b)
	return nil
}

func TestHubLayersWireViewIsRedacted(t *testing.T) {
	u, _, _ := updaterWithStoredSettings(t)
	u.state = "waiting_idle"
	u.busy = []busyItem{{MachineID: "m1", Machine: "laptop", SessionID: "sess-7", Title: "PRIVATE-TITLE"}}
	v := u.viewIn(i18n.En)
	hub := hubLayerOf(t, v)
	if hub["state"] != "waiting" {
		t.Fatalf("hub state = %v, want waiting", hub["state"])
	}
	if b, _ := json.Marshal(publicUpdateView(v, i18n.En)); strings.Contains(string(b), "PRIVATE-TITLE") || strings.Contains(string(b), "sess-7") {
		t.Fatalf("the broadcast leaks a title or ref: %s", b)
	}
}

func TestHubLayersDetailIsAuthorizedOnlyAndCarriesTitles(t *testing.T) {
	u, _, _ := updaterWithStoredSettings(t)
	u.state = "waiting_idle"
	u.busy = []busyItem{{MachineID: "m1", Machine: "laptop", SessionID: "sess-7", Title: "PRIVATE-TITLE"}}
	mux := http.NewServeMux()
	u.routes(mux)
	handler := logRequests(u.h, mux)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/hub/update/layers/hub", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "PRIVATE-TITLE") {
		t.Fatalf("detail = %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/hub/update/layers/nobody", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown item = %d, want 404", rec.Code)
	}
}

func TestHubLayersRevisionMovesOnlyOnChange(t *testing.T) {
	u, _, _ := updaterWithStoredSettings(t)
	u.state = "idle"
	u.viewIn(i18n.En)
	rev := u.lastLayers.Revision
	u.viewIn(i18n.En)
	if u.lastLayers.Revision != rev {
		t.Fatalf("revision moved without a change: %d -> %d", rev, u.lastLayers.Revision)
	}
	u.state = "failed"
	u.viewIn(i18n.En)
	if u.lastLayers.Revision != rev+1 {
		t.Fatalf("revision after a change = %d, want %d", u.lastLayers.Revision, rev+1)
	}
	if u.lastLayers.Epoch == "" {
		t.Fatal("no epoch")
	}
}

func TestHistoryRecordCarriesLayerSummary(t *testing.T) {
	u, _, _ := updaterWithStoredSettings(t)
	u.state = "updated"
	if err := u.record(context.Background(), updateRecord{ToBuild: 202612100001, Result: "updated"}); err != nil {
		t.Fatal(err)
	}
	u.mu.Lock()
	got := u.settings.History[len(u.settings.History)-1]
	u.mu.Unlock()
	if len(got.Layers) == 0 || got.Layers[0].Layer != "hub" || got.Layers[0].State != "switched" {
		t.Fatalf("history layers = %+v", got.Layers)
	}
}
