package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// catReport builds an extensions.report for the assistant manager carrying the given categories.
func catReport(cats ...extwire.ExtensionAlertCategory) *extwire.Report {
	return &extwire.Report{NotifyCategoriesDeclared: true, NotifyCategories: cats}
}

func cat(id, priority string, enabled bool) extwire.ExtensionAlertCategory {
	return extwire.ExtensionAlertCategory{
		Extension:     "cat-ext",
		ExtensionName: "Cat Extension",
		ID:            extwire.ExtensionAlertCategoryID(id),
		Title:         "Category " + id,
		Priority:      extwire.ExtensionAlertPriority(priority),
		Enabled:       enabled,
	}
}

// TestNotifyCategoriesAlertCategory covers the six resolution cases of design section 6.4 at the resolver itself.
func TestNotifyCategoriesAlertCategory(t *testing.T) {
	h := newTestHub(t)
	const mgr = assistantwire.AssistantID

	// Case 1a: no report at all (manager never reported).
	if p, off, code := h.alertCategory(mgr, "cat-ext", "reminders"); p != "" || off || code != "" {
		t.Fatalf("nil report: priority=%q off=%v code=%q", p, off, code)
	}

	// Case 1b: an older manager reports without the declared flag, even with category rows present.
	h.keepExtReport(mgr, &extwire.Report{NotifyCategories: []extwire.ExtensionAlertCategory{cat("reminders", "P2", true)}})
	if p, off, code := h.alertCategory(mgr, "cat-ext", "anything"); p != "" || off || code != "" {
		t.Fatalf("older manager: priority=%q off=%v code=%q", p, off, code)
	}

	// Case 2: the report declares categories but lists none for this extension (report not caught up).
	h.keepExtReport(mgr, catReport(
		extwire.ExtensionAlertCategory{Extension: "other-ext", ID: "news", Priority: extwire.ExtensionAlertPriorityP1, Enabled: true},
	))
	if p, off, code := h.alertCategory(mgr, "cat-ext", "anything"); p != "" || off || code != "" {
		t.Fatalf("extension absent from report: priority=%q off=%v code=%q", p, off, code)
	}

	// The extension now has two categories.
	h.keepExtReport(mgr, catReport(
		cat("reminders", "P2", true),
		cat("failures", "P0", false),
	))

	// Case 3: categories declared, request names none -> category_required.
	if p, off, code := h.alertCategory(mgr, "cat-ext", ""); code != codeCategoryRequired || p != "" || off {
		t.Fatalf("missing category: priority=%q off=%v code=%q", p, off, code)
	}

	// Case 4: named id is not declared -> unknown_category.
	if p, off, code := h.alertCategory(mgr, "cat-ext", "nope"); code != codeUnknownCategory || p != "" || off {
		t.Fatalf("unknown category: priority=%q off=%v code=%q", p, off, code)
	}

	// Case 5: switched-off category -> its priority is still returned but off=true and no code.
	if p, off, code := h.alertCategory(mgr, "cat-ext", "failures"); p != "P0" || !off || code != "" {
		t.Fatalf("disabled category: priority=%q off=%v code=%q", p, off, code)
	}

	// Case 6: enabled category -> priority and off=false.
	if p, off, code := h.alertCategory(mgr, "cat-ext", "reminders"); p != "P2" || off || code != "" {
		t.Fatalf("enabled category: priority=%q off=%v code=%q", p, off, code)
	}

	// A different extension with no categories in the report is case 2: any category (or none) is accepted unchecked.
	if p, off, code := h.alertCategory(mgr, "other-ext", "reminders"); p != "" || off || code != "" {
		t.Fatalf("other extension with a category but no reported categories: priority=%q off=%v code=%q", p, off, code)
	}
	if _, _, code := h.alertCategory(mgr, "other-ext", ""); code != "" {
		t.Fatalf("other extension without a category but no reported categories: code=%q, want accepted", code)
	}

	// With both extensions reported, a category id belonging to cat-ext is unknown to other-ext.
	h.keepExtReport(mgr, catReport(
		cat("reminders", "P2", true),
		cat("failures", "P0", false),
		extwire.ExtensionAlertCategory{Extension: "other-ext", ID: "digest", Priority: extwire.ExtensionAlertPriorityP1, Enabled: true},
	))
	if _, _, code := h.alertCategory(mgr, "other-ext", "reminders"); code != codeUnknownCategory {
		t.Fatalf("cross-extension category id: code=%q, want %q", code, codeUnknownCategory)
	}
	if p, off, code := h.alertCategory(mgr, "other-ext", "digest"); p != "P1" || off || code != "" {
		t.Fatalf("other extension's own category: priority=%q off=%v code=%q", p, off, code)
	}
}

// categoryTestServer wires a test hub with one ws_notify client and the fake extension token issuer.
func categoryTestServer(t *testing.T) (h *Hub, srv *httptest.Server, post func(token, body string) (int, map[string]any), next func() map[string]any, drain func()) {
	t.Helper()
	h = newTestHub(t)
	disablePushGradingForTest(t, h.push)
	c := &client{device: "phone-1", out: make(chan []byte, 16)}
	addTestClient(h, c)
	h.onClientMessage(context.Background(), c, []byte(`{"type":"client_hello","features":["ws_notify"]}`))
	<-c.out // client_hello_ack
	srv = httptest.NewServer(h.routes())
	t.Cleanup(srv.Close)
	post = func(token, body string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/notify", strings.NewReader(body))
		req.Header = http.Header{"Authorization": {"Bearer " + token}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	next = func() map[string]any {
		t.Helper()
		select {
		case raw := <-c.out:
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			return m
		default:
			return nil
		}
	}
	drain = func() {
		t.Helper()
		for {
			select {
			case <-c.out:
			default:
				return
			}
		}
	}
	return h, srv, post, next, drain
}

func extensionNotification(t *testing.T, m map[string]any) map[string]any {
	t.Helper()
	en, ok := m["extension_notification"].(map[string]any)
	if !ok {
		t.Fatalf("ws notify has no extension_notification: %v", m)
	}
	return en
}

// TestNotifyCategoriesAPI exercises the HTTP contract end to end: credential gate, the four resolution outcomes,
// the payload field, the muted path with no event or intercept, scriptNotify dropping category, and the hello flag.
func TestNotifyCategoriesAPI(t *testing.T) {
	h, _, post, next, drain := categoryTestServer(t)
	ext := extTokensOf(t, h)
	catTok := ext.issue("cat-ext", "Cat Extension", []string{extension.ScopeNotify})

	// A non-extension credential (the master token) may not name a category.
	if code, out := post(h.cfg.Token, `{"title":"t","category":"reminders"}`); code != http.StatusBadRequest ||
		!strings.Contains(out["error"].(string), "category is only accepted for extension callers") {
		t.Fatalf("non-extension category: code=%d out=%v", code, out)
	}

	// A malformed category id is rejected by validate with the spec message.
	if code, out := post(catTok, `{"title":"t","category":"Bad Id!"}`); code != http.StatusBadRequest ||
		!strings.Contains(out["error"].(string), "category is not a category id") {
		t.Fatalf("bad category id: code=%d out=%v", code, out)
	}

	// An older manager (no declared flag): any category is accepted unchecked and echoed in the payload.
	h.keepExtReport(assistantwire.AssistantID, &extwire.Report{})
	if code, out := post(catTok, `{"title":"Old manager alert","category":"legacy-cat"}`); code != http.StatusOK || out["sent"] != true {
		t.Fatalf("older manager category: code=%d out=%v", code, out)
	}
	m := next()
	if m == nil || m["type"] != "notify" {
		t.Fatalf("ws notify for older manager: %v", m)
	}
	en := extensionNotification(t, m)
	if en["extension"] != "cat-ext" || en["category"] != "legacy-cat" {
		t.Fatalf("older manager payload: %v", en)
	}

	// An uncategorized alert from an extension caller carries extension_notification but no category key.
	if code, out := post(catTok, `{"title":"No category"}`); code != http.StatusOK || out["sent"] != true {
		t.Fatalf("extension without category on older manager: code=%d out=%v", code, out)
	}
	m = next()
	if m == nil {
		t.Fatal("ws notify missing")
	}
	en = extensionNotification(t, m)
	if _, ok := en["category"]; ok {
		t.Fatalf("category must be absent when the request named none: %v", en)
	}

	// The report declares categories only for another extension: this caller's category is accepted unchecked.
	h.keepExtReport(assistantwire.AssistantID, catReport(
		extwire.ExtensionAlertCategory{Extension: "some-other-ext", ID: "news", Priority: extwire.ExtensionAlertPriorityP1, Enabled: true},
	))
	if code, out := post(catTok, `{"title":"Report not caught up","category":"anything"}`); code != http.StatusOK || out["sent"] != true {
		t.Fatalf("extension absent from categories: code=%d out=%v", code, out)
	}
	m = next()
	if m == nil {
		t.Fatal("ws notify missing")
	}
	if en := extensionNotification(t, m); en["category"] != "anything" {
		t.Fatalf("unchecked category payload: %v", en)
	}

	// The extension declares categories now: a request without one is 400 category_required.
	h.keepExtReport(assistantwire.AssistantID, catReport(
		cat("reminders", "P2", true),
		cat("failures", "P0", true),
	))
	drain()
	if code, out := post(catTok, `{"title":"Missing category"}`); code != http.StatusBadRequest || out["code"] != codeCategoryRequired {
		t.Fatalf("category_required: code=%d out=%v", code, out)
	}
	if m := next(); m != nil {
		t.Fatalf("category_required must not notify: %v", m)
	}

	// An unknown id is 400 unknown_category.
	if code, out := post(catTok, `{"title":"Unknown","category":"nope"}`); code != http.StatusBadRequest || out["code"] != codeUnknownCategory {
		t.Fatalf("unknown_category: code=%d out=%v", code, out)
	}
	if m := next(); m != nil {
		t.Fatalf("unknown_category must not notify: %v", m)
	}

	// An enabled category is delivered and the WS/push payload carries its id.
	if code, out := post(catTok, `{"title":"Time for a water break","body":"drink","category":"reminders"}`); code != http.StatusOK || out["sent"] != true {
		t.Fatalf("enabled category: code=%d out=%v", code, out)
	}
	m = next()
	if m == nil || m["type"] != "notify" || m["title"] != "Time for a water break" {
		t.Fatalf("ws notify for enabled category: %v", m)
	}
	if en := extensionNotification(t, m); en["category"] != "reminders" || en["extension"] != "cat-ext" {
		t.Fatalf("categorized payload: %v", en)
	}

	// A switched-off category answers the existing muted path: no delivery, no WS event, no intercept record.
	h.keepExtReport(assistantwire.AssistantID, catReport(
		cat("reminders", "P2", false),
		cat("failures", "P0", true),
	))
	drain()
	if code, out := post(catTok, `{"title":"Muted kind","category":"reminders"}`); code != http.StatusOK ||
		out["sent"] != false || out["reason"] != "muted" {
		t.Fatalf("muted category: code=%d out=%v", code, out)
	}
	if m := next(); m != nil {
		t.Fatalf("muted category produced a ws notify: %v", m)
	}
	if view := h.push.heldPushesView("", 0); len(view) != 0 {
		t.Fatalf("muted category recorded intercepts: %+v", view)
	}

	// `personad notify` (the node's notify method) never carries a category even if the params include one.
	machine := &Machine{hub: h, cfg: MachineConfig{ID: "box1", Name: "Studio"}}
	out, err := machine.onRequest(context.Background(), "notify", json.RawMessage(
		`{"title":"Script alert","session_id":"s1","category":"reminders","actions":[{"id":"x","title":"x"}],"ui":"u"}`))
	if err != nil {
		t.Fatal(err)
	}
	res, ok := out.(wire.NotifyResult)
	if !ok || !res.Sent {
		t.Fatalf("script notify: %#v", out)
	}
	sm := next()
	if sm == nil || sm["machine_id"] != "box1" {
		t.Fatalf("script ws notify: %v", sm)
	}
	if _, ok := sm["extension_notification"]; ok {
		t.Fatalf("personad notify must not carry extension_notification/category: %v", sm)
	}
	if _, ok := sm["category"]; ok {
		t.Fatalf("personad notify must not carry category at top level: %v", sm)
	}

	// The hub advertises the new feature in its hello.
	if !slices.Contains(h.hello().Features, proto.FeatureExtensionNotifyCategories) {
		t.Fatalf("hello features %v lack %q", h.hello().Features, proto.FeatureExtensionNotifyCategories)
	}
}

// TestNotifyCategoriesPriorityDefault proves the category priority becomes the default push_level only when the
// request omitted push_level: with push grading at its default (on), a P2 category is graded P2 and held silent,
// while an explicit P0 on the same category is delivered; an explicit P2 on a P0 category is held as P2.
func TestNotifyCategoriesPriorityDefault(t *testing.T) {
	h, _, post, next, _ := categoryTestServer(t)
	// categoryTestServer disables grading; re-enable the in-memory default switch explicitly.
	sw, cache := h.push.gradingRuntimes()
	sw.Override(true, true)
	cache.invalidate()

	ext := extTokensOf(t, h)
	tok := ext.issue("prio-ext", "Prio Extension", []string{extension.ScopeNotify})
	h.keepExtReport(assistantwire.AssistantID, catReport(
		extwire.ExtensionAlertCategory{Extension: "prio-ext", ID: "quiet", Title: "Quiet", Priority: extwire.ExtensionAlertPriorityP2, Enabled: true},
		extwire.ExtensionAlertCategory{Extension: "prio-ext", ID: "loud", Title: "Loud", Priority: extwire.ExtensionAlertPriorityP0, Enabled: true},
	))

	// P2 category, no push_level: the category priority is the effective level and grading silences it.
	code, out := post(tok, `{"title":"Quiet category","category":"quiet"}`)
	if code != http.StatusOK || out["sent"] != false || out["held"] != true || out["reason"] != interceptReasonP2 {
		t.Fatalf("P2 default grading: code=%d out=%v", code, out)
	}
	view := h.push.heldPushesView(assistantwire.AssistantID, 0)
	if len(view) != 1 || view[0].Level != assistantwire.LevelP2 || view[0].Reason != interceptReasonP2 {
		t.Fatalf("P2 intercept record: %+v", view)
	}
	if m := next(); m != nil {
		t.Fatalf("held P2 alert must not reach ws: %v", m)
	}

	// Explicit push_level P0 wins over the P2 category priority: delivered with the category in the payload.
	code, out = post(tok, `{"title":"Explicit P0","category":"quiet","push_level":"P0"}`)
	if code != http.StatusOK || out["sent"] != true {
		t.Fatalf("explicit P0 over P2 category: code=%d out=%v", code, out)
	}
	m := next()
	if m == nil {
		t.Fatal("explicit P0 alert missing ws event")
	}
	if en := extensionNotification(t, m); en["category"] != "quiet" {
		t.Fatalf("explicit-level payload category: %v", en)
	}

	// Explicit P2 wins over a P0 category: graded P2 and held silent.
	code, out = post(tok, `{"title":"Explicit P2","category":"loud","push_level":"P2"}`)
	if code != http.StatusOK || out["reason"] != interceptReasonP2 {
		t.Fatalf("explicit P2 over P0 category: code=%d out=%v", code, out)
	}
	if m := next(); m != nil {
		t.Fatalf("explicit P2 held must not reach ws: %v", m)
	}
}
