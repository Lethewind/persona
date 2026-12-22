package extmgr

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

// A meetings_section contribution goes through the standard extension UI discovery, consent, render, action and
// invalidation routes: listed under placement=meetings_section and in the full list (older clients filter by the
// placements they know), rendered full size with meetings and calls, enforces HTTPS-only links and open_url, and
// cannot be pushed onto a page stack.
func TestExtensionMeetingsSection(t *testing.T) {
	h, _ := extensionTestHub(t)
	mux := h.routes()
	master := h.cfg.Token
	dir := uiPackage(t)
	file := filepath.Join(dir, extension.ManifestFile)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	const card = `{"id": "card", "title": "用量", "placement": "overview_card", "opens": "nav"}`
	if !strings.Contains(string(raw), card) {
		t.Fatal("uiPackage changed: no card to replace with meetings_section")
	}
	raw = []byte(strings.Replace(string(raw), card, `{"id": "ongoing", "title": "进行中的会议", "placement": "meetings_section"}`, 1))
	if err := os.WriteFile(file, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	code, preview := call(t, mux, "POST", "/api/v1/extensions/-/preview", master, `{"source":"dir:`+dir+`"}`)
	if code != 200 || !strings.Contains(fmt.Sprint(preview["permissions"]), "会议页里的一节") {
		t.Fatalf("meetings_section consent: %d %v", code, preview)
	}
	code, installed := call(t, mux, "POST", "/api/v1/extensions/-/install", master,
		fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, preview["preview_id"], preview["permissions_digest"]))
	if code != 200 {
		t.Fatalf("install: %d %v", code, installed)
	}
	waitLong(t, "meetings_section extension ready", func() bool {
		hp := h.extensions.get("example-ui")
		return hp != nil && hp.proc != nil && hp.proc.Ready()
	})

	_, listed := call(t, mux, "GET", "/api/v1/extensions/-/ui?placement=meetings_section&platform=web", master, "")
	places, _ := listed["ui"].([]any)
	if len(places) != 1 || !strings.Contains(fmt.Sprint(places), "placement:meetings_section") || !strings.Contains(fmt.Sprint(places), "size:full") {
		t.Fatalf("meetings_section places: %v", listed)
	}
	_, all := call(t, mux, "GET", "/api/v1/extensions/-/ui?platform=web", master, "")
	if !strings.Contains(fmt.Sprint(all["ui"]), "placement:meetings_section") {
		t.Fatalf("full UI list omitted meetings_section: %v", all)
	}

	ctx := `"context":{"platform":"web","ui_version":18}`
	// Renders both an ongoing meeting (with meeting ID copy action and HTTPS join link) and an ongoing call.
	code, drawn := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/ongoing", master, `{`+ctx+`}`)
	if code != 200 || !strings.Contains(fmt.Sprint(drawn), "Weekly Architecture Sync") || !strings.Contains(fmt.Sprint(drawn), "Quick Call") ||
		!strings.Contains(fmt.Sprint(drawn), "https://meet.example.com/j/123456789") {
		t.Fatalf("draw ongoing meetings: %d %v", code, drawn)
	}

	// Empty state returns cleanly (HTTP 200 with empty sections).
	code, empty := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/ongoing", master, `{"state":"empty",`+ctx+`}`)
	if code != 200 || !strings.Contains(fmt.Sprint(empty["view"]), "sections:[]") {
		t.Fatalf("empty meetings_section: %d %v", code, empty)
	}

	// Unsupported also maps to 404 unsupported.
	code, unsup := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/ongoing", master, `{"state":"unsupported",`+ctx+`}`)
	if code != 404 || unsup["code"] != "unsupported" {
		t.Fatalf("unsupported meetings_section: %d %v", code, unsup)
	}

	// Unsafe link inside view is refused (502 plugin_failed).
	code, bad := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/ongoing", master, `{"state":"bad-link",`+ctx+`}`)
	if code != 502 {
		t.Fatalf("javascript: link in meetings_section accepted: %d %v", code, bad)
	}

	// Action open_url enforces HTTPS-only (rejects javascript: and http:, allows https:).
	code, okURL := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/ongoing", master,
		`{"action":"navigate","state":"{\"open_url\":\"https://meet.example.com/j/123456789\"}",`+ctx+`}`)
	if code != 200 || okURL["open_url"] != "https://meet.example.com/j/123456789" {
		t.Fatalf("https open_url refused: %d %v", code, okURL)
	}
	for _, unsafe := range []string{"javascript:alert(1)", "http://meet.example.com/j/123456789"} {
		code, resp := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/ongoing", master,
			fmt.Sprintf(`{"action":"navigate","state":%q,%s}`, fmt.Sprintf(`{"open_url":%q}`, unsafe), ctx))
		if code == 200 {
			t.Fatalf("unsafe open_url %q accepted: %v", unsafe, resp)
		}
	}

	// Another page cannot push meetings_section onto a stack.
	if code, pushed := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/list", master,
		`{"action":"navigate","state":"{\"push\":{\"ui\":\"ongoing\"}}",`+ctx+`}`); code == 200 {
		t.Fatalf("page pushed meetings_section: %v", pushed)
	}
	// meetings_section cannot push itself without naming a full page.
	if code, pushed := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/ongoing", master,
		`{"action":"navigate","state":"{\"push\":{\"state\":\"next\"}}",`+ctx+`}`); code == 200 {
		t.Fatalf("meetings_section pushed itself: %v", pushed)
	}
}
