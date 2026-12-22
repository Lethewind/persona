package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// collectStreamActionSlots mirrors apple/Shared/ExtensionStreamTree.swift:slots(action:)
// (skipping only "push" sub-objects) so any action ID that would make ExtensionPageStream.freeze
// see slots.count != 1 (throwing topology) is caught here.
func collectStreamActionSlots(t *testing.T, v *wire.View) map[string]int {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal view: %v", err)
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal view: %v", err)
	}
	counts := map[string]int{}
	var visit func(any)
	visit = func(value any) {
		switch node := value.(type) {
		case map[string]any:
			for name, child := range node {
				if m, ok := child.(map[string]any); ok {
					if id, ok := m["id"].(string); ok && name != "push" {
						counts[id]++
						continue
					}
				}
				visit(child)
			}
		case []any:
			for _, child := range node {
				visit(child)
			}
		}
	}
	visit(doc)
	return counts
}

// assertUniqueStreamActionIDs checks both ExtensionStreamTree.slots(action:) uniqueness
// (excluding "push") and ExtensionStreamTree.validate()'s action-field uniqueness & 1..128 bound.
func assertUniqueStreamActionIDs(t *testing.T, label string, v *wire.View) {
	t.Helper()
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("%s: wire.CheckView failed: %v", label, err)
	}
	slots := collectStreamActionSlots(t, v)
	for id, n := range slots {
		if n != 1 {
			t.Fatalf("%s: duplicate action slot id %q appeared %d times (ExtensionStreamTree.slots requires 1)", label, id, n)
		}
		if runes := utf8.RuneCountInString(id); runes < 1 || runes > actionIDMost || len(id) > actionIDMost {
			t.Fatalf("%s: action slot id %q length invalid (bytes=%d runes=%d, want 1..%d)", label, id, len(id), runes, actionIDMost)
		}
	}

	// Mirror ExtensionStreamTree.validate() actionFields uniqueness check.
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("%s: marshal view: %v", label, err)
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s: unmarshal view: %v", label, err)
	}
	actionFields := map[string]bool{
		"action": true, "actions": true, "load": true, "expand": true,
		"comment": true, "reply": true, "context": true, "mark_viewed": true,
		"draft": true, "resolve": true, "discard": true,
	}
	seen := map[string]bool{}
	var validate func(any, bool)
	validate = func(value any, isAction bool) {
		switch node := value.(type) {
		case map[string]any:
			if isAction {
				if id, ok := node["id"].(string); ok {
					if seen[id] {
						t.Fatalf("%s: ExtensionStreamTree.validate duplicate action id %q", label, id)
					}
					if runes := utf8.RuneCountInString(id); runes < 1 || runes > actionIDMost {
						t.Fatalf("%s: ExtensionStreamTree.validate action id %q out of 1..128 bounds", label, id)
					}
					seen[id] = true
				}
			}
			for name, child := range node {
				if name == "values" {
					continue
				}
				validate(child, actionFields[name])
			}
		case []any:
			for _, child := range node {
				validate(child, isAction)
			}
		}
	}
	validate(doc, false)
}

func TestCollectStreamActionSlotsRespectsPushExclusionAndDetectsDuplicates(t *testing.T) {
	// A push sub-object inside an action is ignored (matching ExtensionStreamTree.slots name != "push"),
	// while two controls with the same action ID are counted as 2.
	v := &wire.View{
		Title: "synthetic",
		Tabs:  &wire.Tabs{Name: "space", Value: "all", Action: wire.Action{ID: "dup"}},
		Sections: []wire.Section{{
			Items: []wire.Component{
				{Type: wire.ComponentRow, Title: "A", Action: &wire.Action{ID: "dup", Values: map[string]string{"space": "a"}}},
				{Type: wire.ComponentButton, Title: "B", Action: &wire.Action{ID: "go-new", Push: &wire.Push{UI: "new", State: "dup"}}},
			},
		}},
	}
	slots := collectStreamActionSlots(t, v)
	if slots["dup"] != 2 {
		t.Fatalf("expected dup slot count 2, got %d (%v)", slots["dup"], slots)
	}
	if slots["go-new"] != 1 {
		t.Fatalf("expected go-new slot count 1, got %d (%v)", slots["go-new"], slots)
	}
}

func TestAllUIAndStatesHaveUniqueActionIDs(t *testing.T) {
	fixClock(t)
	longSlug := "long-" + strings.Repeat("a", 135)
	longSID := "sid-" + strings.Repeat("b", 135)
	archived := spaceTrack("archived-space", "已归档空间")
	archived["archived"] = true
	hugeMD := strings.Repeat("# Line\nBody text ", 200)

	scenarios := []struct {
		name      string
		hub       *fakeHub
		uiStates  map[string][]string
		uiVersion []int
	}{
		{
			name: "zero_spaces",
			hub:  &fakeHub{},
			uiStates: map[string][]string{
				"home":  {"", "all", "gone"},
				"space": {"", "all", "gone"},
				"new":   {""},
				"edit":  {"", "all"},
			},
			uiVersion: []int{0, 2, 3, 4, 6, 8, 12},
		},
		{
			name: "tabs_mode_multi_spaces_with_edge_ids",
			hub: &fakeHub{
				tracks: []map[string]any{
					spaceTrack("reading", "阅读"),
					spaceTrack("travel", "旅行"),
					spaceTrack("family", "家庭"),
					spaceTrack(longSlug, "超长标识空间"),
					archived,
				},
				chats: map[string][]map[string]any{
					"reading": {
						chat("r-1", "书单", testNow.Add(-1*time.Minute)),
						chat("dup-sid", "重复会话甲", testNow.Add(-2*time.Minute)),
						chat("", "空标识会话", testNow.Add(-3*time.Minute)),
						chat(longSID, "超长标识会话", testNow.Add(-4*time.Minute)),
					},
					"travel": {
						chat("t-1", "机票", testNow.Add(-5*time.Minute)),
						chat("dup-sid", "重复会话乙", testNow.Add(-6*time.Minute)),
						chat("", "空标识会话乙", testNow.Add(-7*time.Minute)),
					},
					"family": {
						chat("f-1", "周末计划", testNow.Add(-8*time.Minute)),
					},
					"archived-space": {
						chat("a-1", "历史对话", testNow.Add(-9*time.Minute)),
					},
				},
				md: map[string]string{
					"reading": "# 阅读\n每月读两本书。\n",
					"travel":  hugeMD,
				},
				launchers: &TrackLaunchers{
					Default: TrackLauncherDefault{Launcher: "claude", Model: "claude-sonnet-4-6"},
					Launchers: []TrackLauncher{
						{Name: "claude", DisplayName: "Claude Code", DefaultModel: "claude-sonnet-4-6"},
					},
				},
			},
			uiStates: map[string][]string{
				"home":  {"", "all", "reading", "travel", longSlug, "archived-space", "gone", "health"},
				"space": {"", "all", "reading", "travel", longSlug, "archived-space", "gone", "health"},
				"new":   {"", "reading"},
				"edit":  {"", "all", "reading", "travel", "bad/slug"},
			},
			uiVersion: []int{0, 1, 2, 3, 4, 6, 8, 12},
		},
		{
			name: "filter_mode_many_spaces",
			hub: &fakeHub{
				tracks: spacesNamed(8),
				chats: map[string][]map[string]any{
					"space-0": {chat("s-0a", "零甲", testNow.Add(-1*time.Minute)), chat("s-0b", "零乙", testNow.Add(-2*time.Minute))},
					"space-1": {chat("s-1a", "一甲", testNow.Add(-3*time.Minute))},
					"space-3": {chat("s-3a", "三甲", testNow.Add(-4*time.Minute)), chat("s-3b", "三乙", testNow.Add(-5*time.Minute))},
				},
				md: map[string]string{
					"space-0": "# 空间 0\n摘要 0",
					"space-3": "# 空间 3\n摘要 3",
				},
			},
			uiStates: map[string][]string{
				"home":  {"", "all", "space-0", "space-3", "gone"},
				"space": {"", "all", "space-0", "space-3", "gone"},
				"new":   {""},
				"edit":  {"", "all", "space-0", "space-3"},
			},
			uiVersion: []int{0, 2, 3, 4, 6, 8, 12},
		},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			a := sc.hub.start(t)
			for _, ui := range []string{"home", "space", "new", "edit"} {
				for _, state := range sc.uiStates[ui] {
					for _, ver := range sc.uiVersion {
						label := fmt.Sprintf("%s/ui=%s/state=%q/v=%d", sc.name, ui, state, ver)
						v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
							Contribution: ui,
							State:        state,
							UIVersion:    ver,
							TZ:           "UTC",
						}})
						if err != nil {
							t.Fatalf("%s: render error: %v", label, err)
						}
						assertUniqueStreamActionIDs(t, label, v)
					}
				}
			}
		})
	}
}

func TestNewAndLegacyActionIDsRouteIdentically(t *testing.T) {
	fixClock(t)
	longSlug := "long-" + strings.Repeat("a", 135)
	longSID := "sid-" + strings.Repeat("b", 135)

	f := &fakeHub{
		tracks: []map[string]any{
			spaceTrack("reading", "阅读"),
			spaceTrack("travel", "旅行"),
			spaceTrack(longSlug, "超长标识"),
		},
		chats: map[string][]map[string]any{
			"reading": {
				chat("r-1", "读书笔记", testNow.Add(-2*time.Minute)),
				chat("dup-1", "共享会话甲", testNow.Add(-3*time.Minute)),
				chat(longSID, "超长会话", testNow.Add(-4*time.Minute)),
			},
			"travel": {
				chat("t-1", "旅行清单", testNow.Add(-5*time.Minute)),
				chat("dup-1", "共享会话乙", testNow.Add(-6*time.Minute)),
			},
		},
		md: map[string]string{
			"reading": "# 阅读\n长期书单\n",
			"travel":  "# 旅行\n出行清单\n",
		},
	}
	a := f.start(t)

	// 1. Render home overview (UI v8 native stream) and exercise every emitted action ID.
	home, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "home", State: "", UIVersion: 8, TZ: "UTC"}})
	if err != nil {
		t.Fatalf("render home: %v", err)
	}
	assertUniqueStreamActionIDs(t, "home_v8", home)
	if home.Tabs == nil || home.Tabs.Action.ID != switchActionID {
		t.Fatalf("expected tabs action id %q, got %#v", switchActionID, home.Tabs)
	}

	// Switcher: new ("switch") vs legacy ("pick") with values.
	for _, tc := range []struct {
		name     string
		action   string
		values   map[string]string
		wantView string
		wantPush string
	}{
		{"new_tabs_switch_space", "switch", map[string]string{"space": "travel"}, "travel", ""},
		{"new_tabs_switch_all", "switch", map[string]string{"space": "all"}, "all", ""},
		{"new_tabs_switch_new", "switch", map[string]string{"space": "new"}, "", "new"},
		{"new_row_pick_with_values", "pick:travel", map[string]string{"space": "travel"}, "travel", ""},
		{"new_row_pick_without_values", "pick:travel", nil, "travel", ""},
		{"new_row_pick_new_without_values", "pick:new", nil, "", "new"},
		{"legacy_pick_with_values", "pick", map[string]string{"space": "travel"}, "travel", ""},
		{"legacy_pick_all_with_values", "pick", map[string]string{"space": "all"}, "all", ""},
		{"legacy_pick_new_with_values", "pick", map[string]string{"space": "new"}, "", "new"},
	} {
		t.Run("pick_"+tc.name, func(t *testing.T) {
			res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "home", State: "all", Action: tc.action, Values: tc.values, UIVersion: 8,
			}})
			if err != nil || res == nil {
				t.Fatalf("action(%q, %v) = %#v, %v", tc.action, tc.values, res, err)
			}
			if tc.wantPush != "" {
				if res.Push == nil || res.Push.UI != tc.wantPush {
					t.Fatalf("expected push UI=%q, got %#v", tc.wantPush, res.Push)
				}
				return
			}
			if res.View == nil || res.View.State != tc.wantView {
				t.Fatalf("expected view state=%q, got %#v", tc.wantView, res.View)
			}
			assertUniqueStreamActionIDs(t, "action_"+tc.name, res.View)
		})
	}

	// Exercise the actual emitted space rows from home overview (including normal and >128-char hashed slug).
	for _, row := range home.Sections[0].Items {
		if row.Action == nil {
			t.Fatalf("space row missing action: %#v", row)
		}
		res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "home", State: home.State, Action: row.Action.ID, Values: row.Action.Values, UIVersion: 8,
		}})
		if err != nil || res == nil || res.View == nil {
			t.Fatalf("emitted space row action %q (%v) failed: res=%#v err=%v", row.Action.ID, row.Action.Values, res, err)
		}
		if want := row.Action.Values["space"]; res.View.State != want {
			t.Fatalf("emitted space row action %q landed on state %q, want %q", row.Action.ID, res.View.State, want)
		}
		assertUniqueStreamActionIDs(t, "emitted_pick_"+row.Action.ID, res.View)
	}

	// Exercise the actual emitted chat rows from home overview (including normal, duplicate sid #2, and >128-char hashed sid).
	seenURLs := map[string]bool{}
	for _, row := range home.Sections[1].Items {
		if row.Action == nil {
			t.Fatalf("chat row missing action: %#v", row)
		}
		res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "home", State: home.State, Action: row.Action.ID, Values: row.Action.Values, UIVersion: 8,
		}})
		if err != nil || res == nil {
			t.Fatalf("emitted chat row action %q failed: res=%#v err=%v", row.Action.ID, res, err)
		}
		wantURL := conversationURL(row.Action.Values["mid"], row.Action.Values["slug"], row.Action.Values["sid"])
		if res.OpenURL != wantURL {
			t.Fatalf("emitted chat row action %q OpenURL = %q, want %q", row.Action.ID, res.OpenURL, wantURL)
		}
		seenURLs[res.OpenURL] = true
	}
	if len(seenURLs) != 5 {
		t.Fatalf("expected 5 distinct opened conversation URLs, got %d: %v", len(seenURLs), seenURLs)
	}

	// Chat: new ("chat:<sid>", disambiguated "chat:<sid>#2", suffix fallback) vs legacy ("chat").
	for _, tc := range []struct {
		name    string
		action  string
		state   string
		values  map[string]string
		wantURL string
	}{
		{"new_chat_with_values", "chat:r-1", "all", map[string]string{"mid": "m1", "slug": "reading", "sid": "r-1"}, "persona://tracks/m1/reading/r-1"},
		{"new_chat_disambiguated", "chat:dup-1#2", "all", map[string]string{"mid": "m1", "slug": "travel", "sid": "dup-1"}, "persona://tracks/m1/travel/dup-1"},
		{"new_chat_suffix_fallback", "chat:r-1", "reading", map[string]string{"mid": "m1"}, "persona://tracks/m1/reading/r-1"},
		{"new_chat_hash_with_values", "chat#h:0123456789abcdef", "all", map[string]string{"mid": "m1", "slug": "reading", "sid": longSID}, "persona://tracks/m1/reading/" + longSID},
		{"legacy_chat_with_values", "chat", "all", map[string]string{"mid": "m1", "slug": "reading", "sid": "r-1"}, "persona://tracks/m1/reading/r-1"},
	} {
		t.Run("chat_"+tc.name, func(t *testing.T) {
			res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "home", State: tc.state, Action: tc.action, Values: tc.values, UIVersion: 8,
			}})
			if err != nil || res == nil || res.OpenURL != tc.wantURL {
				t.Fatalf("chat(%q) = %#v, %v; want OpenURL=%q", tc.action, res, err, tc.wantURL)
			}
		})
	}

	// Edit picker: render and exercise every emitted edit:<slug> / edit#h:... row plus legacy "edit".
	editPicker, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "edit", State: "", UIVersion: 8}})
	if err != nil {
		t.Fatalf("render edit picker: %v", err)
	}
	assertUniqueStreamActionIDs(t, "edit_picker", editPicker)
	editRows := 0
	for _, it := range editPicker.Sections[0].Items {
		if it.Type != wire.ComponentRow {
			continue
		}
		editRows++
		res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "edit", Action: it.Action.ID, Values: it.Action.Values, UIVersion: 8,
		}})
		if err != nil || res == nil || res.Push == nil || res.Push.UI != "edit" || res.Push.State != it.Action.Values["slug"] {
			t.Fatalf("emitted edit picker row %q failed: res=%#v err=%v", it.Action.ID, res, err)
		}
	}
	if editRows != 3 {
		t.Fatalf("expected 3 edit picker rows, got %d", editRows)
	}
	// Legacy edit with values, new edit:<slug> without values, and edit#h with values.
	for _, tc := range []struct {
		name      string
		action    string
		values    map[string]string
		wantState string
	}{
		{"legacy_edit_values", "edit", map[string]string{"slug": "reading"}, "reading"},
		{"new_edit_slug_no_values", "edit:travel", nil, "travel"},
		{"new_edit_hash_values", "edit#h:0123456789abcdef", map[string]string{"slug": longSlug}, longSlug},
	} {
		t.Run("edit_"+tc.name, func(t *testing.T) {
			res, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				Contribution: "edit", Action: tc.action, Values: tc.values, UIVersion: 8,
			}})
			if err != nil || res == nil || res.Push == nil || res.Push.UI != "edit" || res.Push.State != tc.wantState {
				t.Fatalf("edit(%q) = %#v, %v; want Push edit/%q", tc.action, res, err, tc.wantState)
			}
		})
	}
}
