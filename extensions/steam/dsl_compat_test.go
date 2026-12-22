package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func dslNav(version int, locale string) wire.UIParams {
	return wire.UIParams{Contribution: extensionID, Size: wire.SizeFull, Placement: wire.PlacementNavPage, UIVersion: version, Locale: locale}
}

func checkDSLVersion(view wire.View, version int) error {
	if err := wire.CheckView(&view); err != nil {
		return err
	}
	if version < 14 && view.Model != nil {
		return fmt.Errorf("v%d: unexpected local model", version)
	}
	for _, section := range view.Sections {
		if version < 15 && section.Visible != nil {
			return fmt.Errorf("v%d: section %q uses visible", version, section.Key)
		}
		for _, item := range section.Items {
			if version < 15 && item.Visible != nil {
				return fmt.Errorf("v%d: item %q uses visible", version, item.Key)
			}
			if version < 14 && (item.Type == wire.ComponentControlBar || len(item.Bindings) > 0 || item.Action != nil && item.Action.Set != nil) {
				return fmt.Errorf("v%d: item %q requires local controls", version, item.Key)
			}
			if item.Type == wire.ComponentControlBar && (view.Model == nil || view.Model.AdditionalProperties[item.Bind] == nil) {
				return fmt.Errorf("control_bar %q has no initial value for %q", item.Key, item.Bind)
			}
		}
	}
	return nil
}

func visibleDSLKeys(t *testing.T, view wire.View, model map[string]any, keys ...string) []string {
	t.Helper()
	visible := func(condition *wire.BindableBoolean) bool {
		t.Helper()
		if condition == nil {
			return true
		}
		value, err := wire.EvalExpr(*condition, model)
		show, ok := value.(bool)
		if err != nil || !ok {
			t.Fatalf("visible %s: got %v, %v", *condition, value, err)
		}
		return show
	}
	var shown []string
	for _, section := range view.Sections {
		if !visible(section.Visible) {
			continue
		}
		for _, item := range section.Items {
			if slices.Contains(keys, item.Key) && visible(item.Visible) {
				shown = append(shown, item.Key)
			}
		}
	}
	return shown
}

func TestDSLControlAndVisibilityContract(t *testing.T) {
	view, err := wire.DecodeCheckedViewJSON([]byte(`{"model":{"mode":"guide"},"sections":[
		{"items":[{"type":"control_bar","kind":"pills","bind":"mode","options":[
			{"label":"Guide","value":"guide"},{"label":"Practice","value":"practice"}]},
			{"type":"text","text":{"$expr":["get","mode"]}}]}
	]}`))
	requireStoreOK(t, err)
	requireStoreOK(t, checkDSLVersion(view, 14))
	bar := view.Sections[0].Items[0]
	for _, option := range bar.Options {
		var mode string
		requireStoreOK(t, json.Unmarshal(option.Value, &mode))
		label, err := wire.EvalExpr(view.Sections[0].Items[1].Bindings["text"], map[string]any{bar.Bind: mode})
		if err != nil || label != mode {
			t.Fatalf("v14 selection %q: label %v, %v", mode, label, err)
		}
	}
	var panels []wire.Section
	requireStoreOK(t, json.Unmarshal([]byte(`[
		{"visible":{"$expr":["eq",["get","mode"],"guide"]},"items":[{"type":"text","key":"guide","text":"Guide"}]},
		{"items":[{"type":"text","key":"practice","text":"Practice","visible":{"$expr":["eq",["get","mode"],"practice"]}}]}
	]`), &panels))
	view.Sections = append(view.Sections, panels...)
	requireStoreOK(t, checkDSLVersion(view, 15))
	for _, option := range bar.Options {
		var mode string
		requireStoreOK(t, json.Unmarshal(option.Value, &mode))
		shown := visibleDSLKeys(t, view, map[string]any{bar.Bind: mode}, "guide", "practice")
		if !slices.Equal(shown, []string{mode}) {
			t.Fatalf("mode %q: expected just the selected panel, got %v", mode, shown)
		}
	}
	if checkDSLVersion(view, 14) == nil {
		t.Fatal("v14 accepted visible panels")
	}
	view.Sections[1].Visible = nil
	if checkDSLVersion(view, 14) == nil {
		t.Fatal("v14 accepted component visibility")
	}
	view.Sections[2].Items[0].Visible = nil
	if shown := visibleDSLKeys(t, view, nil, "guide", "practice"); len(shown) != 2 {
		t.Fatalf("stripping visible alone should expose both panels: %v", shown)
	}
	view.Sections = view.Sections[:2]
	requireStoreOK(t, checkDSLVersion(view, 14))
	if shown := visibleDSLKeys(t, view, nil, "guide", "practice"); !slices.Equal(shown, []string{"guide"}) {
		t.Fatalf("downgrade leaked inactive content: %v", shown)
	}
	view.Sections[0].Items = []wire.Component{bar}
	view.Model = nil
	if checkDSLVersion(view, 12) == nil {
		t.Fatal("v12 accepted a control_bar")
	}
}

func TestDSLSteamNavigation(t *testing.T) {
	fake := newFakeSteam(t, time.Second)
	steam := &app{}
	host := startCacheHost(t, steam, fake.http, fake.key, t.TempDir(), fmt.Sprintf(`{"steam_id":%q}`, fixtureID), time.Now)
	for _, version := range []int{12, 14, 15} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			nav := dslNav(version, "en")
			overview := viewAnswer(t, host, nav)
			requireStoreOK(t, checkDSLVersion(overview, version))
			var tonight wire.View
			if version < 15 {
				tonight = act(t, host, nav, overview, tonightAction, nil)
			} else {
				tonight = detailActionView(t, steam, nav, overview, tonightAction, nil)
			}
			requireStoreOK(t, checkDSLVersion(tonight, version))
			if version < 15 {
				mood := findComponentByKey(tonight, "tonight-mood")
				if mood == nil || mood.Type != wire.ComponentSegmented || mood.Action == nil || mood.Action.ID == "" {
					t.Fatalf("missing server-backed mood control: %+v", mood)
				}
				changed := act(t, host, nav, tonight, mood.Action.ID, map[string]string{mood.Name: tonightMoodShort})
				requireStoreOK(t, checkDSLVersion(changed, version))
				if got := findComponentByKey(changed, mood.Key); got == nil || got.Value != tonightMoodShort {
					t.Fatalf("fallback did not switch moods: %+v", got)
				}
			} else {
				if tonight.Model == nil {
					t.Fatal("v15 tonight view missing local DataModel")
				}
				budgetBar := findComponentByKey(tonight, "tonight-budget-bar")
				moodBar := findComponentByKey(tonight, "tonight-mood-bar")
				if budgetBar == nil || budgetBar.Type != wire.ComponentControlBar || moodBar == nil || moodBar.Type != wire.ComponentControlBar {
					t.Fatalf("v15 tonight view missing control_bars: budget=%+v mood=%+v", budgetBar, moodBar)
				}
				for _, b := range tonightBudgets {
					for _, m := range tonightMoods {
						visibleSections := 0
						for _, sec := range tonight.Sections {
							if sec.Visible == nil {
								continue
							}
							val, err := wire.EvalExpr(*sec.Visible, map[string]any{tonightBudgetField: b, tonightMoodField: m})
							if err != nil {
								t.Fatalf("eval visible for %s/%s: %v", b, m, err)
							}
							if show, _ := val.(bool); show {
								visibleSections++
							}
						}
						if visibleSections != 1 {
							t.Fatalf("v15 tonight (%s,%s): expected exactly 1 visible pick section, got %d", b, m, visibleSections)
						}
					}
				}
			}
		})
	}
}
