package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/rulebook"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// All fixtures in this file are 100% synthetic neutral English data.

type uiRulebookHub struct {
	mu              sync.Mutex
	configs         []hubapi.RulebookConfig
	entries         []hubapi.LedgerEntry
	nextID          int
	listCalls       int
	writeCalls      int
	withdrawCalls   int
	lastWriteReq    hubapi.LedgerWriteRequest
	lastWithdrawReq hubapi.LedgerWithdrawRequest
	rulebooksErr    error
	ledgerErr       error
	writeErr        error
	withdrawErr     error
}

func newUIRulebookHub() *uiRulebookHub {
	t0 := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	expSoon := time.Date(2026, 12, 4, 23, 59, 59, 0, time.UTC)
	expPast := time.Date(2026, 11, 10, 23, 59, 59, 0, time.UTC)
	return &uiRulebookHub{
		configs: []hubapi.RulebookConfig{
			{
				Slug:        "ops-policy",
				Title:       "Shared Operations Policy",
				Description: "Active cross-project rules for supervisory workflows.",
				Groups:      []string{"workflow", "release", "security"},
				MaxLines:    150,
				MaxBytes:    16384,
				Writers:     hubapi.RulebookWriters{Roles: []string{"main"}, AppUI: true},
				Materialize: hubapi.RulebookMaterialize{Enabled: true, TargetSlug: "ops-policy"},
			},
			{
				Slug:        "project:alpha",
				Title:       "Project Alpha Rules",
				Description: "Release and review policy for project alpha.",
				Groups:      []string{"review", "deploy"},
				MaxLines:    80,
				MaxBytes:    8192,
				Writers:     hubapi.RulebookWriters{Roles: []string{"main"}, AppUI: true},
			},
		},
		entries: []hubapi.LedgerEntry{
			{
				ID:     "rb-1",
				Type:   "rule",
				Text:   "Require review before release.",
				At:     t0,
				Status: "superseded",
				By:     "user",
				Trust:  "user_verbatim",
				Tags:   []string{"rulebook:ops-policy"},
				Rule: &hubapi.LedgerRule{
					Rulebook:       "ops-policy",
					Key:            "release.review",
					Group:          "release",
					Priority:       75,
					ProvenanceNote: "11-20 owner instruction",
				},
			},
			{
				ID:         "rb-2",
				Type:       "rule",
				Text:       "Require two independent reviews before production release.",
				Supersedes: "rb-1",
				At:         t0.Add(48 * time.Hour),
				Status:     "active",
				By:         "user",
				Trust:      "user_verbatim",
				Tags:       []string{"rulebook:ops-policy"},
				Rule: &hubapi.LedgerRule{
					Rulebook:       "ops-policy",
					Key:            "release.review",
					Group:          "release",
					Priority:       95,
					ProvenanceNote: "11-22 owner update",
					SupersedeNote:  "tightened to two reviewers",
					ReviewBy:       "2026-11-30",
				},
			},
			{
				ID:        "rb-3",
				Type:      "rule",
				Text:      "Pause automated canary rollouts during freeze window.",
				At:        t0.Add(72 * time.Hour),
				ExpiresAt: &expSoon,
				Status:    "active",
				By:        "enkeep",
				Trust:     "agent",
				Tags:      []string{"rulebook:ops-policy"},
				Rule: &hubapi.LedgerRule{
					Rulebook:       "ops-policy",
					Key:            "workflow.freeze",
					Group:          "workflow",
					Priority:       50,
					ProvenanceNote: "11-23 change board",
					UntilCondition: "until release cutover finishes",
				},
			},
			{
				ID:        "rb-4",
				Type:      "rule",
				Text:      "Legacy temporary debug flag override.",
				At:        t0.Add(-10 * 24 * time.Hour),
				ExpiresAt: &expPast,
				Status:    "expired",
				By:        "user",
				Trust:     "user_verbatim",
				Tags:      []string{"rulebook:ops-policy"},
				Rule: &hubapi.LedgerRule{
					Rulebook: "ops-policy",
					Key:      "security.legacy-flag",
					Group:    "security",
					Priority: 40,
				},
			},
			{
				ID:     "rb-alpha-1",
				Type:   "rule",
				Text:   "Run smoke suite before tagging project alpha releases.",
				At:     t0.Add(24 * time.Hour),
				Status: "active",
				By:     "user",
				Trust:  "user_verbatim",
				Tags:   []string{"rulebook:project:alpha"},
				Rule: &hubapi.LedgerRule{
					Rulebook:       "project:alpha",
					Key:            "deploy.smoke",
					Group:          "deploy",
					Priority:       80,
					ProvenanceNote: "11-21 checklist",
				},
			},
		},
		nextID: 100,
	}
}

func (f *uiRulebookHub) Rulebooks(context.Context) ([]hubapi.RulebookConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rulebooksErr != nil {
		return nil, f.rulebooksErr
	}
	return slices.Clone(f.configs), nil
}

func (f *uiRulebookHub) LedgerRaw(_ context.Context, q hubapi.LedgerQuery) ([]hubapi.LedgerEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCalls++
	if f.ledgerErr != nil {
		return nil, f.ledgerErr
	}
	replaced := map[string]bool{}
	for _, e := range f.entries {
		if e.Supersedes != "" && e.Status != "wrong" {
			replaced[e.Supersedes] = true
		}
	}
	var out []hubapi.LedgerEntry
	for _, e := range f.entries {
		if q.Type != "" && e.Type != q.Type {
			continue
		}
		if q.Tag != "" && !slices.Contains(e.Tags, q.Tag) {
			continue
		}
		cp := e
		if replaced[cp.ID] && cp.Status == "active" {
			cp.Status = "superseded"
		}
		if q.Status == "active" && cp.Status != "active" {
			continue
		}
		out = append(out, cp)
	}
	return out, nil
}

func (f *uiRulebookHub) WriteEntry(_ context.Context, req hubapi.LedgerWriteRequest) (hubapi.LedgerWriteResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writeCalls++
	f.lastWriteReq = req
	if f.writeErr != nil {
		return hubapi.LedgerWriteResult{}, f.writeErr
	}
	e := req.Entry
	f.nextID++
	e.ID = fmt.Sprintf("rb-%d", f.nextID)
	if e.Status == "" {
		e.Status = "active"
	}
	if req.OwnerUIToken != "" {
		e.By = "user"
		e.Trust = "user_verbatim"
		e.Source.UI = "enkeep-memory"
	}
	if e.At.IsZero() {
		e.At = time.Date(2026, 12, 1, 12, 0, f.nextID%60, 0, time.UTC)
	}
	// Mark superseded and replaced entries inactive in mock storage.
	if e.Supersedes != "" {
		for i := range f.entries {
			if f.entries[i].ID == e.Supersedes {
				f.entries[i].Status = "superseded"
			}
		}
	}
	for _, rid := range req.ReplaceIDs {
		for i := range f.entries {
			if f.entries[i].ID == rid {
				f.entries[i].Status = "superseded"
			}
		}
	}
	f.entries = append(f.entries, e)
	return hubapi.LedgerWriteResult{Entry: e, ID: e.ID, HeadID: e.ID, ReplacedIDs: req.ReplaceIDs}, nil
}

func (f *uiRulebookHub) WithdrawEntry(_ context.Context, req hubapi.LedgerWithdrawRequest) (hubapi.LedgerWithdrawResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.withdrawCalls++
	f.lastWithdrawReq = req
	if f.withdrawErr != nil {
		return hubapi.LedgerWithdrawResult{}, f.withdrawErr
	}
	for i := range f.entries {
		if f.entries[i].ID == req.ID {
			f.entries[i].Status = req.Status
			if f.entries[i].Rule != nil {
				r := *f.entries[i].Rule
				r.SupersedeNote = req.Reason
				f.entries[i].Rule = &r
			}
			break
		}
	}
	f.nextID++
	term := hubapi.LedgerEntry{
		ID:         fmt.Sprintf("rbw-%d", f.nextID),
		Type:       "rule",
		Supersedes: req.ID,
		Status:     req.Status,
		Tags:       []string{"rulebook:" + req.Rulebook},
		At:         time.Date(2026, 12, 1, 12, 30, f.nextID%60, 0, time.UTC),
		Rule: &hubapi.LedgerRule{
			Rulebook:      req.Rulebook,
			SupersedeNote: req.Reason,
		},
	}
	f.entries = append(f.entries, term)
	return hubapi.LedgerWithdrawResult{Entry: term, ID: term.ID, HeadID: term.ID}, nil
}

func rulebookUIApp(t *testing.T, hub hubapi.RulebookClient) *app {
	t.Helper()
	a := v4App(t)
	seed(a)
	svc := rulebook.NewService(hub, nil, time.UTC)
	svc.Now = func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }
	a.rb = svc
	return a
}

// renderStrict validates every rendered View against BOTH wire.ValidateJSON("View", raw) and wire.CheckView(v).
func renderStrict(t *testing.T, a *app, s page, locale string) (*wire.View, string) {
	t.Helper()
	r := &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(s), Locale: locale, UIVersion: 6}}
	v, err := a.home(context.Background(), r)
	if err != nil {
		t.Fatalf("home(%+v, %s): %v", s, locale, err)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal view(%+v, %s): %v", s, locale, err)
	}
	if err := wire.ValidateJSON("View", raw); err != nil {
		t.Fatalf("ValidateJSON(View) failed for %+v (%s): %v\n%s", s, locale, err, raw)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("CheckView failed for %+v (%s): %v\n%s", s, locale, err, raw)
	}
	return v, string(raw)
}

func callUIActionRPC(t *testing.T, a *app, s page, action string, values map[string]string, ownerToken, locale string) (*wire.ActionResult, page, string) {
	t.Helper()
	payload := map[string]any{
		"contribution": "enkeep-memory",
		"state":        ext.EncodeState(s),
		"action":       action,
		"values":       values,
		"placement":    wire.PlacementNavPage,
		"size":         wire.SizeFull,
		"ui_version":   6,
		"locale":       locale,
	}
	if ownerToken != "" {
		payload["owner_ui_token"] = ownerToken
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal ui.action params: %v", err)
	}
	if err := wire.ValidateJSON("UIParams", raw); err != nil {
		t.Fatalf("ui.action params fail ValidateJSON(UIParams): %v\n%s", err, raw)
	}
	r := &ext.UIRequest{Hub: a.hub}
	if err := json.Unmarshal(raw, &r.UIParams); err != nil {
		t.Fatalf("unmarshal wire.UIParams: %v", err)
	}
	if r.OwnerUIToken != ownerToken {
		t.Fatalf("wire.UIParams.OwnerUIToken = %q, want %q", r.OwnerUIToken, ownerToken)
	}
	res, err := a.homeAction(context.Background(), r)
	if err != nil {
		t.Fatalf("ui.action %q failed: %v", action, err)
	}
	if res == nil {
		t.Fatalf("ui.action %q returned nil ActionResult", action)
	}
	var next page
	var viewJSON string
	if res.View != nil {
		b, err := json.Marshal(res.View)
		if err != nil {
			t.Fatalf("marshal action view: %v", err)
		}
		if err := wire.ValidateJSON("View", b); err != nil {
			t.Fatalf("action %q view fails ValidateJSON: %v\n%s", action, err, b)
		}
		if err := wire.CheckView(res.View); err != nil {
			t.Fatalf("action %q view fails CheckView: %v\n%s", action, err, b)
		}
		viewJSON = string(b)
		_ = json.Unmarshal([]byte(res.View.State), &next)
	}
	return res, next, viewJSON
}

func TestRulebookNavInvariantEntriesAndDeepLinks(t *testing.T) {
	fh := newUIRulebookHub()
	a := rulebookUIApp(t, fh)

	// 1. PR1 navigation keeps the bar at four top-level tabs in both languages;
	// rulebooks stays a deep page, never a top-level tab.
	for _, loc := range []string{"zh-Hans", "en"} {
		tabs := barTabs(trOf(loc))
		if len(tabs) != 4 {
			t.Fatalf("barTabs(%s) len = %d, want 4", loc, len(tabs))
		}
		for _, tb := range tabs {
			if tb.Value == tabRulebooks {
				t.Fatalf("barTabs(%s) must never add a rulebooks tab: %+v", loc, tabs)
			}
		}
	}

	// 2. The manage page carries the Managed Rulebooks entry pushing into Open:"rulebooks".
	// Like the ledger subpage, an Open page does not draw the top tab bar; the bar itself
	// is covered by the four-tab assertion above.
	manageV, manageEN := renderStrict(t, a, page{Tab: tabStart, Open: "manage"}, "en")
	foundManagePush := false
	for _, act := range wire.Actions(manageV) {
		if act.Push != nil {
			var pushed page
			if err := json.Unmarshal([]byte(act.Push.State), &pushed); err == nil && pushed.Open == tabRulebooks {
				foundManagePush = true
				break
			}
		}
	}
	if !strings.Contains(manageEN, "Managed rulebooks") || !foundManagePush {
		t.Fatalf("manage page missing rulebooks push entry: foundPush=%v json=%s", foundManagePush, manageEN)
	}

	// 3. Rule & Guardrail Ledger page shows prominent top entry card pushing into rulebooks & quick jumps.
	ledgerV, ledgerEN := renderStrict(t, a, page{Tab: tabStart, Open: "ledger"}, "en")
	foundLedgerPush := false
	for _, act := range wire.Actions(ledgerV) {
		if act.Push != nil {
			var pushed page
			if err := json.Unmarshal([]byte(act.Push.State), &pushed); err == nil && pushed.Open == tabRulebooks {
				foundLedgerPush = true
				break
			}
		}
	}
	if !foundLedgerPush {
		t.Fatalf("ledger page missing push action to Open:%s", tabRulebooks)
	}
	for _, want := range []string{"Managed rulebooks (Hub ledger)", "Shared Operations Policy", "Project Alpha Rules"} {
		if !strings.Contains(ledgerEN, want) {
			t.Errorf("ledger page missing %q", want)
		}
	}

	// 4. Deep-link routes (including colon-containing slug "project:alpha" and bare rbe:<id>) all validate cleanly.
	routes := []page{
		{Tab: tabRulebooks},
		{Tab: tabStart, Open: "rulebooks"},
		{Tab: tabStart, Open: "rb:ops-policy"},
		{Tab: tabStart, Open: "rb:project:alpha"},
		{Tab: tabStart, Open: "rb:ops-policy:new"},
		{Tab: tabStart, Open: "rb:ops-policy:preview"},
		{Tab: tabStart, Open: "rb:ops-policy:history"},
		{Tab: tabStart, Open: "rbe:ops-policy/rb-2"},
		{Tab: tabStart, Open: "rbe:rb-2"},
		{Tab: tabStart, Open: "rbe:ops-policy/rb-1"},
	}
	for _, p := range routes {
		_, zh := renderStrict(t, a, p, "zh-Hans")
		_, en := renderStrict(t, a, p, "en")
		if zh == en {
			t.Errorf("route %+v rendered identically in zh-Hans and en", p)
		}
	}
}

func TestRulebookOverviewBudgetGroupedListFilterSearchAndSwitch(t *testing.T) {
	fh := newUIRulebookHub()
	a := rulebookUIApp(t, fh)

	// Detail view displays title, description, active/history counts, line & byte progress bars, grouped rules, and switcher.
	v, raw := renderStrict(t, a, page{Tab: tabStart, Open: "rb:ops-policy"}, "en")
	for _, want := range []string{
		"Shared Operations Policy",
		"Active cross-project rules for supervisory workflows.",
		"Line budget:",
		"Byte budget:",
		"Switch rulebook",
		"Project Alpha Rules",
		"release.review",
		"11-22 owner update",
		"[Hard P95]",
		"workflow.freeze",
		"Review due",
		"Due in 3d",
		"Edit",
		"Retire",
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("rb:ops-policy missing %q", want)
		}
	}
	// Verify two Progress components exist with valid ratios [0, 1].
	progressCount := 0
	for _, sec := range v.Sections {
		for _, item := range sec.Items {
			if item.Type == wire.ComponentProgress {
				progressCount++
				if item.Ratio == nil || *item.Ratio < 0 || *item.Ratio > 1 {
					t.Errorf("invalid progress ratio: %+v", item)
				}
			}
		}
	}
	if progressCount != 2 {
		t.Fatalf("expected 2 budget progress bars (lines + bytes), got %d", progressCount)
	}

	// Filter by group:release shows release.review and hides workflow.freeze.
	_, next, filtered := callUIActionRPC(t, a, page{Tab: tabStart, Open: "rb:ops-policy"}, "rb:filter", map[string]string{"rb_filter": "group:release"}, "", "en")
	if next.Show != "group:release" {
		t.Fatalf("expected Show=group:release, got %q", next.Show)
	}
	if !strings.Contains(filtered, "release.review") || strings.Contains(filtered, "workflow.freeze") {
		t.Errorf("group filter mismatch: %s", filtered)
	}

	// Search by provenance note / text matches only the expected entry.
	_, next, searched := callUIActionRPC(t, a, page{Tab: tabStart, Open: "rb:ops-policy"}, "rb:search", map[string]string{"q": "canary"}, "", "en")
	if next.Query != "canary" {
		t.Fatalf("expected Query=canary, got %q", next.Query)
	}
	if !strings.Contains(searched, "workflow.freeze") || strings.Contains(searched, "release.review") {
		t.Errorf("search filter mismatch: %s", searched)
	}

	// Switch rulebook via rb:switch action.
	_, switchedPage, switchedJSON := callUIActionRPC(t, a, page{Tab: tabStart, Open: "rb:ops-policy"}, "rb:switch", map[string]string{"rulebook": "project:alpha"}, "", "en")
	if switchedPage.Open != "rb:project:alpha" || !strings.Contains(switchedJSON, "deploy.smoke") {
		t.Fatalf("rb:switch failed: next=%+v json=%s", switchedPage, switchedJSON)
	}

	// Empty rulebooks catalog renders neutral guidance state.
	emptyHub := &uiRulebookHub{configs: []hubapi.RulebookConfig{}}
	emptyApp := rulebookUIApp(t, emptyHub)
	_, emptyJSON := renderStrict(t, emptyApp, page{Tab: tabStart, Open: "rulebooks"}, "en")
	if !strings.Contains(emptyJSON, "No managed rulebooks configured") {
		t.Fatalf("expected empty guidance, got: %s", emptyJSON)
	}
}

func TestRulebookActionsOwnerUITokenCreateEditRetireRestoreAndCacheClear(t *testing.T) {
	fh := newUIRulebookHub()
	a := rulebookUIApp(t, fh)

	// Warm the read cache first.
	renderStrict(t, a, page{Tab: tabStart, Open: "rb:ops-policy"}, "en")
	callsBeforeWrite := fh.listCalls

	// 1. Create rule via ui.action RPC with top-level owner_ui_token.
	tokenCreate := "oui-create-secret-token-01"
	res, next, viewJSON := callUIActionRPC(t, a,
		page{Tab: tabStart, Open: "rb:ops-policy:new"},
		"rb:create:ops-policy",
		map[string]string{
			"rulebook":        "ops-policy",
			"group":           "security",
			"key":             "security.audit-log",
			"text":            "Record every production deployment in the central audit log.",
			"priority":        "95",
			"provenance_note": "12-01 security review",
		},
		tokenCreate,
		"en",
	)
	if fh.writeCalls != 1 || fh.lastWriteReq.OwnerUIToken != tokenCreate {
		t.Fatalf("owner_ui_token not forwarded on create: writes=%d got=%q", fh.writeCalls, fh.lastWriteReq.OwnerUIToken)
	}
	// Ensure token is never leaked into rendered View, State, or Toast.
	if strings.Contains(viewJSON, tokenCreate) || strings.Contains(res.Toast, tokenCreate) {
		t.Fatal("owner_ui_token leaked into UI response")
	}
	if next.Open != "rb:ops-policy" {
		t.Fatalf("expected navigation back to rb:ops-policy after create, got %q", next.Open)
	}
	if !strings.Contains(viewJSON, "security.audit-log") {
		t.Fatalf("newly created rule missing from refreshed view: %s", viewJSON)
	}
	if fh.listCalls <= callsBeforeWrite {
		t.Fatalf("expected cache invalidation and hub re-fetch after create (before=%d after=%d)", callsBeforeWrite, fh.listCalls)
	}

	// Locate newly created entry ID.
	var createdID string
	for _, e := range fh.entries {
		if e.Rule != nil && e.Rule.Key == "security.audit-log" {
			createdID = e.ID
		}
	}
	if createdID == "" {
		t.Fatal("created entry not stored in mock hub")
	}

	// 2. Edit/supersede rule via rb:save forwarding owner_ui_token.
	tokenEdit := "oui-edit-secret-token-02"
	_, nextEdit, editView := callUIActionRPC(t, a,
		page{Tab: tabStart, Open: "rbe:ops-policy/" + createdID},
		"rb:save:ops-policy/"+createdID,
		map[string]string{
			"rulebook":        "ops-policy",
			"entry_id":        createdID,
			"group":           "security",
			"key":             "security.audit-log",
			"text":            "Record every production and staging deployment in the central audit log.",
			"priority":        "95",
			"provenance_note": "12-01 security review v2",
			"supersede_note":  "include staging deployments",
		},
		tokenEdit,
		"en",
	)
	if fh.lastWriteReq.OwnerUIToken != tokenEdit || fh.lastWriteReq.Entry.Supersedes != createdID {
		t.Fatalf("edit write mismatch: token=%q supersedes=%q", fh.lastWriteReq.OwnerUIToken, fh.lastWriteReq.Entry.Supersedes)
	}
	if !strings.HasPrefix(nextEdit.Open, "rbe:ops-policy/") || nextEdit.Open == "rbe:ops-policy/"+createdID {
		t.Fatalf("expected navigation to new revision after save, got %q", nextEdit.Open)
	}
	if !strings.Contains(editView, "Supersede history chain (2)") || strings.Contains(editView, tokenEdit) {
		t.Fatalf("edit view missing 2-node supersede chain or leaked token: %s", editView)
	}

	newRevID := strings.TrimPrefix(nextEdit.Open, "rbe:ops-policy/")

	// 3. Retire rule via rb:retire forwarding owner_ui_token.
	tokenRetire := "oui-retire-secret-token-03"
	_, nextRetire, retireView := callUIActionRPC(t, a,
		page{Tab: tabStart, Open: "rbe:ops-policy/" + newRevID},
		"rb:retire:ops-policy/"+newRevID,
		map[string]string{
			"rulebook":      "ops-policy",
			"entry_id":      newRevID,
			"retire_reason": "replaced by automated telemetry",
		},
		tokenRetire,
		"en",
	)
	if fh.withdrawCalls != 1 || fh.lastWithdrawReq.OwnerUIToken != tokenRetire || fh.lastWithdrawReq.Status != "superseded" {
		t.Fatalf("retire mismatch: calls=%d req=%+v", fh.withdrawCalls, fh.lastWithdrawReq)
	}
	if nextRetire.Open != "rb:ops-policy" || strings.Contains(retireView, "security.audit-log") {
		t.Fatalf("retired rule still shown in active view: next=%+v", nextRetire)
	}

	// 4. Restore archived rule rb-1 (superseded revision of release.review) back to active, chaining onto current active head rb-2.
	tokenRestore := "oui-restore-secret-token-04"
	_, nextRestore, restoreView := callUIActionRPC(t, a,
		page{Tab: tabStart, Open: "rbe:ops-policy/rb-1"},
		"rb:restore:ops-policy/rb-1",
		map[string]string{"rulebook": "ops-policy", "entry_id": "rb-1"},
		tokenRestore,
		"en",
	)
	if fh.lastWriteReq.OwnerUIToken != tokenRestore || fh.lastWriteReq.Entry.Supersedes != "rb-2" {
		t.Fatalf("restore must chain onto active head rb-2 with token: req=%+v", fh.lastWriteReq)
	}
	if !strings.HasPrefix(nextRestore.Open, "rbe:ops-policy/") || !strings.Contains(restoreView, "Restored archived version") {
		t.Fatalf("unexpected restore view: next=%+v view=%s", nextRestore, restoreView)
	}
}

func TestRulebookFeedbackSecretConflictBudgetAnd409(t *testing.T) {
	// 1. Secret / credential interception.
	fh := newUIRulebookHub()
	a := rulebookUIApp(t, fh)
	_, nextSec, secView := callUIActionRPC(t, a,
		page{Tab: tabStart, Open: "rb:ops-policy:new"},
		"rb:create:ops-policy",
		map[string]string{
			"rulebook": "ops-policy",
			"group":    "security",
			"text":     "Configure token " + "sk-ant-" + strings.Repeat("x", 32) + " in worker env.",
		},
		"oui-sec-1",
		"en",
	)
	if fh.writeCalls != 0 {
		t.Fatalf("secret rule must be blocked before calling Hub WriteEntry, got %d writes", fh.writeCalls)
	}
	if nextSec.Open != "rb:ops-policy:new" || !strings.Contains(secView, "credential, secret, or token detected") {
		t.Fatalf("expected secret block feedback card, got next=%+v view=%s", nextSec, secView)
	}

	// 2. Ambiguous similarity conflict candidates + one-click consolidate resolution.
	conflictHub := newUIRulebookHub()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	conflictHub.entries = []hubapi.LedgerEntry{
		{
			ID: "rb-c1", Type: "rule", Text: "Run full integration tests before every release cutover.",
			At: t0, Status: "active", Tags: []string{"rulebook:ops-policy"},
			Rule: &hubapi.LedgerRule{Rulebook: "ops-policy", Key: "release.tests-a", Group: "release", Priority: 60},
		},
		{
			ID: "rb-c2", Type: "rule", Text: "Run full integration tests before every release cutover window.",
			At: t0.Add(time.Hour), Status: "active", Tags: []string{"rulebook:ops-policy"},
			Rule: &hubapi.LedgerRule{Rulebook: "ops-policy", Key: "release.tests-b", Group: "release", Priority: 60},
		},
	}
	aConf := rulebookUIApp(t, conflictHub)
	_, nextConf, confView := callUIActionRPC(t, aConf,
		page{Tab: tabStart, Open: "rb:ops-policy:new"},
		"rb:create:ops-policy",
		map[string]string{
			"rulebook": "ops-policy",
			"group":    "release",
			"text":     "Run full integration tests before every release cutover step.",
		},
		"oui-conf-1",
		"en",
	)
	if conflictHub.writeCalls != 0 {
		t.Fatalf("ambiguous conflict must not write automatically, got %d writes", conflictHub.writeCalls)
	}
	for _, want := range []string{"Detected 2 similar or conflicting active rule(s)", "release.tests-a", "release.tests-b", "Consolidate all 2 candidates"} {
		if !strings.Contains(confView, want) {
			t.Errorf("conflict feedback card missing %q: %s", want, confView)
		}
	}
	// Resolve by consolidating all candidates using preserved draft.
	_, nextResolved, resolvedView := callUIActionRPC(t, aConf,
		nextConf,
		"rb:resolve_all:ops-policy",
		map[string]string{"rulebook": "ops-policy"},
		"oui-conf-2",
		"en",
	)
	if conflictHub.writeCalls != 1 || conflictHub.lastWriteReq.OwnerUIToken != "oui-conf-2" {
		t.Fatalf("consolidate resolve did not write with token: writes=%d req=%+v", conflictHub.writeCalls, conflictHub.lastWriteReq)
	}
	if nextResolved.Open != "rb:ops-policy" || !strings.Contains(resolvedView, "Consolidated 2 previous rule(s)") {
		t.Fatalf("unexpected resolved view: next=%+v view=%s", nextResolved, resolvedView)
	}

	// 3. Hard budget exceeded feedback card showing exact line deficit + suggestions.
	tightHub := newUIRulebookHub()
	tightHub.configs[0].MaxLines = 8
	tightHub.configs[0].MaxBytes = 400
	aTight := rulebookUIApp(t, tightHub)
	_, nextBud, budView := callUIActionRPC(t, aTight,
		page{Tab: tabStart, Open: "rb:ops-policy:new"},
		"rb:create:ops-policy",
		map[string]string{
			"rulebook": "ops-policy",
			"group":    "security",
			"key":      "security.overflow",
			"text":     "Additional multi-sentence rule that intentionally exceeds the tight line and byte caps.",
		},
		"oui-bud-1",
		"en",
	)
	if tightHub.writeCalls != 0 {
		t.Fatalf("over-budget write must be blocked before Hub WriteEntry, got %d writes", tightHub.writeCalls)
	}
	if nextBud.Open != "rb:ops-policy:new" || !strings.Contains(budView, "rulebook hard budget exceeded") || !strings.Contains(budView, "over)") {
		t.Fatalf("budget feedback card missing excess details: %s", budView)
	}

	// 4. 409 Conflict error card with current_head_id jump row.
	c409Hub := newUIRulebookHub()
	c409Hub.writeErr = &hubapi.ConflictError{CurrentHeadID: "rb-head-99", Message: "entry already superseded"}
	a409 := rulebookUIApp(t, c409Hub)
	_, next409, view409 := callUIActionRPC(t, a409,
		page{Tab: tabStart, Open: "rbe:ops-policy/rb-2"},
		"rb:save:ops-policy/rb-2",
		map[string]string{
			"rulebook": "ops-policy",
			"entry_id": "rb-2",
			"group":    "release",
			"key":      "release.review",
			"text":     "Require three independent reviews before production release.",
		},
		"oui-409-1",
		"en",
	)
	if next409.Open != "rbe:ops-policy/rb-2" {
		t.Fatalf("409 conflict should stay on entry page with feedback, got %q", next409.Open)
	}
	for _, want := range []string{"409 Conflict", "rb-head-99", "Open latest active revision"} {
		if !strings.Contains(view409, want) {
			t.Errorf("409 conflict feedback card missing %q: %s", want, view409)
		}
	}
}

func TestRulebookPreviewHistoryAndLargePaginationSchema(t *testing.T) {
	fh := newUIRulebookHub()
	// Add a rule containing unsafe markdown syntax (image + javascript link) to prove preview stays schema-valid.
	fh.entries = append(fh.entries, hubapi.LedgerEntry{
		ID:     "rb-md-edge",
		Type:   "rule",
		Text:   "Never embed ![img](https://example.com/a.png) or [link](javascript:alert(1)) in status notes.",
		At:     time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC),
		Status: "active",
		Tags:   []string{"rulebook:ops-policy"},
		Rule:   &hubapi.LedgerRule{Rulebook: "ops-policy", Key: "security.markdown-safe", Group: "security", Priority: 85},
	})
	// Add a terminal withdrawal record with empty text to ensure history rows never emit empty titles.
	fh.entries = append(fh.entries, hubapi.LedgerEntry{
		ID:         "rb-term-1",
		Type:       "rule",
		Supersedes: "rb-1",
		At:         time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC),
		Status:     "wrong",
		Tags:       []string{"rulebook:ops-policy"},
		Rule:       &hubapi.LedgerRule{Rulebook: "ops-policy", SupersedeNote: "duplicate record"},
	})
	a := rulebookUIApp(t, fh)

	// Preview page validates cleanly and contains deterministic Markdown output & SHA-256.
	_, prevEN := renderStrict(t, a, page{Tab: tabStart, Open: "rb:ops-policy:preview"}, "en")
	for _, want := range []string{"GENERATED READ-ONLY VIEW", "sha256:", "## release", "## workflow"} {
		if !strings.Contains(prevEN, want) {
			t.Errorf("preview page missing %q: %s", want, prevEN)
		}
	}

	// History page renders superseded, expired, and wrong entries and supports status filter.
	_, histAll := renderStrict(t, a, page{Tab: tabStart, Open: "rb:ops-policy:history"}, "en")
	for _, want := range []string{"release.review", "security.legacy-flag", "Terminal record (supersedes rb-1)"} {
		if !strings.Contains(histAll, want) {
			t.Errorf("history page missing %q: %s", want, histAll)
		}
	}
	_, nextHist, histExp := callUIActionRPC(t, a,
		page{Tab: tabStart, Open: "rb:ops-policy:history"},
		"rb:filter",
		map[string]string{"rb_hist_filter": "expired"},
		"",
		"en",
	)
	if nextHist.Show != "expired" || !strings.Contains(histExp, "security.legacy-flag") || strings.Contains(histExp, "rb-term-1") {
		t.Errorf("expired history filter mismatch: next=%+v json=%s", nextHist, histExp)
	}

	// Large pagination stress test: 210 synthetic active rules across 3 groups must pass ValidateJSON + CheckView on every page.
	bigHub := &uiRulebookHub{
		configs: []hubapi.RulebookConfig{{
			Slug:     "large-handbook",
			Title:    "Large Synthetic Handbook",
			Groups:   []string{"alpha", "beta", "gamma"},
			MaxLines: 260,
			MaxBytes: 32768,
		}},
		nextID: 1,
	}
	groups := []string{"alpha", "beta", "gamma"}
	for i := 0; i < 210; i++ {
		g := groups[i%len(groups)]
		bigHub.entries = append(bigHub.entries, hubapi.LedgerEntry{
			ID:     fmt.Sprintf("rb-big-%03d", i),
			Type:   "rule",
			Text:   fmt.Sprintf("Synthetic operational policy rule number %03d for %s team.", i, g),
			At:     time.Date(2026, 11, 20, 10, 0, i%60, 0, time.UTC),
			Status: "active",
			Tags:   []string{"rulebook:large-handbook"},
			Rule: &hubapi.LedgerRule{
				Rulebook:       "large-handbook",
				Key:            fmt.Sprintf("%s.rule-%03d", g, i),
				Group:          g,
				Priority:       50 + (i % 45),
				ProvenanceNote: "11-20 policy baseline",
			},
		})
	}
	bigApp := rulebookUIApp(t, bigHub)
	for _, offset := range []string{"", "60", "120", "180"} {
		for _, loc := range []string{"zh-Hans", "en"} {
			renderStrict(t, bigApp, page{Tab: tabStart, Open: "rb:large-handbook", Sub: offset}, loc)
		}
	}
}

func TestRulebookGracefulDegradationWaitingHubAndNoScope(t *testing.T) {
	// Scenario A: Hub lacks both assistant.rulebooks.list and assistant.entries.list (ErrWaitingHub).
	waitAllHub := &uiRulebookHub{
		rulebooksErr: &hubapi.WaitingHub{Change: "I6"},
		ledgerErr:    &hubapi.WaitingHub{Change: "I1"},
	}
	aWait := rulebookUIApp(t, waitAllHub)
	// Existing 5 main tabs + rulebook pages must all render cleanly without errors.
	for _, p := range []page{
		{Tab: tabStart},
		{Tab: tabFacets},
		{Tab: tabPeople},
		{Tab: tabCheck},
		{Tab: tabReview},
		{Tab: tabStart, Open: "ledger"},
		{Tab: tabStart, Open: "rulebooks"},
		{Tab: tabStart, Open: "rb:ops-policy"},
		{Tab: tabStart, Open: "rb:ops-policy:preview"},
		{Tab: tabStart, Open: "rb:ops-policy:history"},
	} {
		renderStrict(t, aWait, p, "en")
		renderStrict(t, aWait, p, "zh-Hans")
	}
	_, waitList := renderStrict(t, aWait, page{Tab: tabStart, Open: "rulebooks"}, "en")
	if !strings.Contains(waitList, "Waiting for Hub managed-rulebook RPC upgrade") {
		t.Fatalf("expected ErrWaitingHub degradation card: %s", waitList)
	}

	// Scenario B: assistant.rulebooks.list returns ErrWaitingHub, while LedgerRaw succeeds -> read-only fallback works!
	fallbackHub := newUIRulebookHub()
	fallbackHub.rulebooksErr = &hubapi.WaitingHub{Change: "I6"}
	aFallback := rulebookUIApp(t, fallbackHub)
	_, fbList := renderStrict(t, aFallback, page{Tab: tabStart, Open: "rulebooks"}, "en")
	if !strings.Contains(fbList, "read-only fallback mode") || !strings.Contains(fbList, "ops-policy") {
		t.Fatalf("expected read-only fallback rulebooks list: %s", fbList)
	}
	_, fbDetail := renderStrict(t, aFallback, page{Tab: tabStart, Open: "rb:ops-policy"}, "en")
	if !strings.Contains(fbDetail, "release.review") || !strings.Contains(fbDetail, "waiting for Hub") {
		t.Fatalf("expected read-only fallback detail with waiting-for-Hub write label: %s", fbDetail)
	}
	renderStrict(t, aFallback, page{Tab: tabStart, Open: "rb:ops-policy:preview"}, "en")
	renderStrict(t, aFallback, page{Tab: tabStart, Open: "rb:ops-policy:history"}, "en")
	renderStrict(t, aFallback, page{Tab: tabStart, Open: "rbe:ops-policy/rb-2"}, "en")

	// Scenario C: Reads succeed, writes return ErrNoScope (assistant.entries.write not granted yet).
	noScopeHub := newUIRulebookHub()
	noScopeHub.writeErr = &hubapi.LedgerDenied{Scope: hubapi.LedgerWriteScope}
	noScopeHub.withdrawErr = &hubapi.LedgerDenied{Scope: hubapi.LedgerWriteScope}
	aNoScope := rulebookUIApp(t, noScopeHub)

	_, _, noScopeCreate := callUIActionRPC(t, aNoScope,
		page{Tab: tabStart, Open: "rb:ops-policy:new"},
		"rb:create:ops-policy",
		map[string]string{
			"rulebook": "ops-policy",
			"group":    "workflow",
			"text":     "Require changelog entry on user-visible updates.",
		},
		"oui-noscope-1",
		"en",
	)
	if !strings.Contains(noScopeCreate, "assistant.entries.write not granted") {
		t.Fatalf("expected ErrNoScope write feedback card on create: %s", noScopeCreate)
	}

	_, _, noScopeRetire := callUIActionRPC(t, aNoScope,
		page{Tab: tabStart, Open: "rbe:ops-policy/rb-2"},
		"rb:retire:ops-policy/rb-2",
		map[string]string{"rulebook": "ops-policy", "entry_id": "rb-2", "retire_reason": "test retire"},
		"oui-noscope-2",
		"en",
	)
	if !strings.Contains(noScopeRetire, "assistant.entries.write not granted") {
		t.Fatalf("expected ErrNoScope write feedback card on retire: %s", noScopeRetire)
	}

	// Scenario D: ListRulebooks itself returns ErrNoScope -> clear permission card without crashing.
	readDeniedHub := &uiRulebookHub{rulebooksErr: &hubapi.LedgerDenied{Scope: hubapi.LedgerScope}}
	aDenied := rulebookUIApp(t, readDeniedHub)
	_, deniedView := renderStrict(t, aDenied, page{Tab: tabStart, Open: "rulebooks"}, "en")
	if !strings.Contains(deniedView, "Ledger scope not granted yet") {
		t.Fatalf("expected ErrNoScope read card: %s", deniedView)
	}
}
