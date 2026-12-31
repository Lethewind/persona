package extmgr

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

// A side panel page goes through the same list, render and action routes as a full page: listed under its own
// placement (and in the full list, which older apps filter by the placements they know), drawn full size, its own
// pushes kept in the panel, and never opened by another page's push.
func TestExtensionSidePanel(t *testing.T) {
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
		t.Fatal("uiPackage changed: no card to turn into a side panel")
	}
	raw = []byte(strings.NewReplacer(card, `{"id": "card", "title": "边栏", "placement": "side_panel", "icon": "doc", "conversation": true}`,
		`"agents.attention"`, `"agents.read"`).Replace(string(raw)))
	if err := os.WriteFile(file, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	code, preview := call(t, mux, "POST", "/api/v1/extensions/-/preview", master, `{"source":"dir:`+dir+`"}`)
	if code != 200 || !strings.Contains(fmt.Sprint(preview["permissions"]), "网页版任意页面旁的右侧栏，切换页面时保持打开") {
		t.Fatalf("side panel consent: %d %v", code, preview)
	}
	code, installed := call(t, mux, "POST", "/api/v1/extensions/-/install", master,
		fmt.Sprintf(`{"preview_id":%q,"permissions_digest":%q}`, preview["preview_id"], preview["permissions_digest"]))
	if code != 200 {
		t.Fatalf("install: %d %v", code, installed)
	}
	waitLong(t, "side panel extension ready", func() bool {
		hp := h.extensions.get("example-ui")
		return hp != nil && hp.proc != nil && hp.proc.Ready()
	})
	_, listed := call(t, mux, "GET", "/api/v1/extensions/-/ui?placement=side_panel&platform=web", master, "")
	places, _ := listed["ui"].([]any)
	if len(places) != 1 || !strings.Contains(fmt.Sprint(places), "placement:side_panel") || !strings.Contains(fmt.Sprint(places), "size:full") ||
		!strings.Contains(fmt.Sprint(places), "conversations:[agent]") || !strings.Contains(fmt.Sprint(places), "icon:doc") {
		t.Fatalf("side panel places: %v", listed)
	}
	_, all := call(t, mux, "GET", "/api/v1/extensions/-/ui?platform=web", master, "")
	if !strings.Contains(fmt.Sprint(all["ui"]), "placement:side_panel") {
		t.Fatalf("the full list leaves the side panel out: %v", all)
	}
	ctx := `"context":{"platform":"web","ui_version":15}`
	code, drawn := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/card", master, `{`+ctx+`}`)
	if code != 200 || !strings.Contains(fmt.Sprint(drawn), "1.2M") {
		t.Fatalf("draw: %d %v", code, drawn)
	}
	code, acted := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/card", master, `{"action":"where","state":"book=1",`+ctx+`}`)
	if code != 200 || acted["toast"] != "card/web book=1" {
		t.Fatalf("action: %d %v", code, acted)
	}
	// it is told the conversation it is beside, of the kinds it may read only
	for kind, told := range map[string]string{"agent": `{"kind":"agent","id":"s1","machine_id":"m1"}`, "assistant": "null"} {
		beside := `{"action":"beside","context":{"platform":"web","ui_version":18,"conversation":{"kind":"` + kind + `","id":"s1","machine_id":"m1"}}}`
		if code, acted := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/card", master, beside); code != 200 || acted["toast"] != told {
			t.Fatalf("beside %s: %d %v", kind, code, acted)
		}
	}
	// the side panel pushes a page of its own
	if code, pushed := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/card", master, `{"action":"push-card",`+ctx+`}`); code != 200 {
		t.Fatalf("its own push: %d %v", code, pushed)
	}
	// another page cannot push the side panel: the user opens it
	if code, pushed := call(t, mux, "POST", "/api/v1/extensions/example-ui/-/ui/list", master, `{"action":"push-card",`+ctx+`}`); code == 200 {
		t.Fatalf("a page pushed the side panel: %v", pushed)
	}
}
