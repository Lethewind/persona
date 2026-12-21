package captures

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// muxHost binds the read route onto a real http.ServeMux, the same method-pattern mux the root Service uses through
// platform.Routes. It reuses readerOnlyHost's writer-free store and full-access/category/track answers.
type muxHost struct {
	readerOnlyHost
	mux *http.ServeMux
}

func (h muxHost) Handle(pattern string, fn http.HandlerFunc) { h.mux.HandleFunc(pattern, fn) }

// captureWireKeys are the JSON field names assistantwire.Capture always emits (the omitempty fields are checked only
// when present). They pin the read plane's wire shape so a switch-off change cannot silently alter the payload.
var captureWireKeys = map[string]bool{
	"id": true, "client_id": true, "created_at": true, "source": true, "kind": true, "text": true,
	"url": true, "space_hint": true, "status": true, "sort": true, "filed_to": true,
	"categories": true, "tagged": true,
}

// TestSwitchOffReadPlaneHTTP is the PR-C4 off-state regression at the routing layer. With the captures write module
// switched off at run time, or built out (persona_without_captures / persona_core_only), the composition binds only the
// Core GET route: GET still returns the persisted rows with their exact JSON shape and sensitivity redaction, while
// POST has no pattern and the method mux answers 405. The same reader-only store drives BriefLines.
func TestSwitchOffReadPlaneHTTP(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	filed := func(id, title string) captureswire.Capture {
		return captureswire.Capture{
			ID: captureswire.CaptureID(id), ClientID: captureswire.ClientID("client-" + id),
			Source: assistantwire.CaptureSourceShareIOS, Kind: assistantwire.CaptureKindText, Text: "note " + id,
			Status: assistantwire.CaptureFiled, CreatedAt: now, UpdatedAt: now,
			Sort:    []byte(`{"title":"` + title + `"}`),
			FiledTo: []byte(`{"kind":"space_file","track":"qa-plain","ref":"inbox/` + id + `.md"}`),
		}
	}
	st := &readerOnlyStore{caps: []captureswire.Capture{
		filed("cap_plain", "Reading list"),
		filed("cap_money", "Budget"),
		filed("cap_untagged", "Mystery"),
	}, tags: map[string][]db.InfoCategory{
		"cap_plain": {{Category: infotag.NoneTagged}},
		"cap_money": {{Category: "finance"}},
	}}

	mux := http.NewServeMux()
	c := New(muxHost{readerOnlyHost: readerOnlyHost{st: st}, mux: mux})
	c.Routes() // exactly the off-composition surface: only GET /api/v1/assistant/captures

	// GET keeps every historical row and its wire shape.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/captures", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET with captures off: %d %s", rec.Code, rec.Body.String())
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &top); err != nil {
		t.Fatalf("decode top-level: %v", err)
	}
	if keys := slices.Sorted(maps.Keys(top)); !slices.Equal(keys, []string{"captures"}) {
		t.Fatalf("top-level JSON keys = %v, want [captures]", keys)
	}
	var list assistantwire.Captures
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(list.Captures) != 3 {
		t.Fatalf("GET preserved %d rows, want 3: %s", len(list.Captures), rec.Body.String())
	}
	for _, raw := range rawCaptures(t, rec.Body.Bytes()) {
		var row map[string]json.RawMessage
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatalf("decode row: %v", err)
		}
		for key := range row {
			if !captureWireKeys[key] {
				t.Errorf("capture row carries undeclared JSON key %q in %s", key, string(raw))
			}
		}
		for _, required := range []string{"id", "client_id", "created_at", "source", "kind", "text", "status", "categories", "tagged"} {
			if _, ok := row[required]; !ok {
				t.Errorf("capture row missing required key %q: %s", required, string(raw))
			}
		}
	}
	byID := map[string]assistantwire.Capture{}
	for _, row := range list.Captures {
		byID[string(row.ID)] = row
	}
	if !byID["cap_plain"].Tagged || !slices.Equal(byID["cap_plain"].Categories, []string{}) {
		t.Errorf("plain row projection = tagged %v cats %v", byID["cap_plain"].Tagged, byID["cap_plain"].Categories)
	}
	if !byID["cap_money"].Tagged || !slices.Equal(byID["cap_money"].Categories, []string{"finance"}) {
		t.Errorf("sensitive row projection = tagged %v cats %v", byID["cap_money"].Tagged, byID["cap_money"].Categories)
	}
	if byID["cap_untagged"].Tagged || byID["cap_untagged"].Categories == nil {
		t.Errorf("untagged row projection = tagged %v cats %v, want false and []", byID["cap_untagged"].Tagged, byID["cap_untagged"].Categories)
	}

	// POST is not bound when the write module is off: the method-aware mux answers 405, never a write.
	postRec := httptest.NewRecorder()
	postReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/captures", strings.NewReader(`{"client_id":"x"}`))
	mux.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST with captures off = %d, want 405; body %s", postRec.Code, postRec.Body.String())
	}
	if len(st.caps) != 3 {
		t.Fatalf("a rejected POST changed the store: %d rows, want 3", len(st.caps))
	}

	// BriefLines keeps projecting the same rows with the sensitivity redaction: the finance and untagged captures are
	// only counted ("2 captures"), never named by title, track or category.
	lines := c.BriefLines(context.Background(), i18n.En, now.Add(-time.Hour))
	want := []string{
		i18n.T(i18n.En, "assistant-captures.filed", i18n.Args{"track": "QA plain", "title": "Reading list"}),
		i18n.T(i18n.En, "assistant-captures.count", i18n.Args{"count": 2}),
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("off-state BriefLines = %q, want %q", lines, want)
	}
	for _, line := range lines {
		if slices.Contains([]string{"Budget", "Mystery", "finance"}, line) {
			t.Errorf("BriefLines names a sensitive/untagged capture: %q", line)
		}
	}
}

// rawCaptures extracts the raw per-row JSON arrays from a {"captures":[...]} body for key-set inspection.
func rawCaptures(t *testing.T, body []byte) []json.RawMessage {
	t.Helper()
	var top struct {
		Captures []json.RawMessage `json:"captures"`
	}
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatalf("decode raw captures: %v", err)
	}
	return top.Captures
}
