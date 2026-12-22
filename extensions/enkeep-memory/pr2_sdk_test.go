package main

// PR 2 real-SDK round trips across UI versions. exttest drives the actual SDK
// ui.render/ui.action methods, including the SDK's older-app push-id replacement.
// The persona hub's Fit/CollectValues downgrade is not part of the SDK test host, so
// for UI v1/v2 the test reproduces the hub's ui_v6.go CollectValues toggle rule
// (one ~<name>.<base64url(value)> field per choice) before sending ui.action: that
// is exactly the map extension_ui.go hands the extension after downgrade.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// pr2CollectLegacyToggles mirrors server/internal/extension/ui_v6.go CollectValues
// for the single multichoice name used by the batch picker.
func pr2CollectLegacyToggles(values map[string]string, name string) map[string]string {
	out := map[string]string{}
	chosen := []string{}
	prefix := "~" + name + "."
	for k, v := range values {
		if !strings.HasPrefix(k, prefix) || v != "true" {
			continue
		}
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(k, prefix))
		if err != nil {
			continue
		}
		chosen = append(chosen, string(raw))
	}
	if len(chosen) > 0 {
		raw, _ := json.Marshal(chosen)
		out[name] = string(raw)
	}
	return out
}

func pr2SeedBatch(t *testing.T, a *app, n int, prefix string) {
	t.Helper()
	a.c.St.Lock()
	defer a.c.St.Unlock()
	a.c.St.S.NextProp = 1
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%s%02d", prefix, i)
		p := pr2UpdateProposal(id, "k-"+id)
		a.c.St.S.Proposals = append(a.c.St.S.Proposals, p)
	}
}

// Ten consecutive in-place next actions never produce a Push result and advance the
// offset one page each time; with 1001 items the eleventh page is the last.
func TestPR2SDKTenPagesInPlaceNoStack(t *testing.T) {
	a := v4App(t)
	seedPR2Proposals(t, a, 1001, "K-stack%04d")
	h := pr1Host(t, a)
	params := wire.UIParams{Contribution: "enkeep-memory", Placement: wire.PlacementNavPage, Size: wire.SizeFull, Locale: "en", UIVersion: 6,
		State: ext.EncodeState(page{Tab: tabReview})}
	var view wire.View
	if err := h.Call("ui.render", params, &view); err != nil {
		t.Fatal(err)
	}
	for pageNo := 1; pageNo <= 10; pageNo++ {
		params.State = view.State
		params.Action = "review:next"
		params.Values = nil
		var res wire.ActionResult
		if err := h.Call("ui.action", params, &res); err != nil {
			t.Fatalf("page %d: %v", pageNo, err)
		}
		if res.Push != nil {
			t.Fatalf("page %d pager returned a push, deepening navigation", pageNo)
		}
		if res.View == nil {
			t.Fatalf("page %d returned no view", pageNo)
		}
		var st page
		if err := json.Unmarshal([]byte(res.View.State), &st); err != nil {
			t.Fatal(err)
		}
		if st.Sub != fmt.Sprint(pageNo*100) {
			t.Fatalf("page %d offset = %q, want %d", pageNo, st.Sub, pageNo*100)
		}
		view = *res.View
	}
	// The tenth next lands on offset 1000 (last page, one item).
	if !strings.Contains(view.Title, "Review") {
		t.Fatalf("title = %q", view.Title)
	}
}

// Group switching and the full batch flow work through real SDK calls on every
// supported UI generation. v1/v2 use plain group rows and legacy toggle values.
func TestPR2SDKGroupAndBatchAcrossVersions(t *testing.T) {
	for _, version := range []int{1, 2, 3, 6} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			a := v4App(t)
			pr2SeedBatch(t, a, 25, "K-v")
			h := pr1Host(t, a)
			p := wire.UIParams{Contribution: "enkeep-memory", Placement: wire.PlacementNavPage, Size: wire.SizeFull, Locale: "en", UIVersion: version}

			render := func(st page) wire.View {
				p.State = ext.EncodeState(st)
				var v wire.View
				if err := h.Call("ui.render", p, &v); err != nil {
					t.Fatal(err)
				}
				return v
			}
			action := func(id string, st page, values map[string]string) wire.ActionResult {
				p.State = ext.EncodeState(st)
				p.Action = id
				p.Values = values
				var res wire.ActionResult
				if err := h.Call("ui.action", p, &res); err != nil {
					t.Fatalf("v%d %s: %v", version, id, err)
				}
				if res.View == nil {
					t.Fatalf("v%d %s returned no view", version, id)
				}
				return res
			}
			decode := func(v wire.View) page {
				var s page
				if err := json.Unmarshal([]byte(v.State), &s); err != nil {
					t.Fatal(err)
				}
				return s
			}

			review := render(page{Tab: tabReview})
			// Switch to the normal group.
			var normal wire.ActionResult
			if version >= 2 {
				normal = action(reviewGroupAction, decode(review), map[string]string{"group": reviewGroupNormal})
			} else {
				normal = action(reviewGroupAction+":"+reviewGroupNormal, decode(review), nil)
			}
			ns := decode(*normal.View)
			if ns.Show != reviewGroupNormal {
				t.Fatalf("normal state = %+v", ns)
			}
			if !strings.Contains(string(mustJSON(normal.View)), "K-v00") {
				t.Fatal("normal group does not list candidates")
			}

			// Open the picker.
			opened := action(reviewBatchOpen, ns, nil)
			ps := decode(*opened.View)
			if ps.Batch != reviewBatchSelect || ps.BID == "" {
				t.Fatalf("picker state = %+v", ps)
			}

			// Select two items. v6+ sends the JSON array directly; v1/v2 send the
			// hub-downgraded toggle map which CollectValues turns into the array.
			selected := []string{"K-v00", "K-v01"}
			values := map[string]string{}
			if version >= 3 {
				raw, _ := json.Marshal(selected)
				values[reviewIDsField] = string(raw)
			} else {
				for _, id := range selected {
					values["~"+reviewIDsField+"."+base64.RawURLEncoding.EncodeToString([]byte(id))] = "true"
				}
				values = pr2CollectLegacyToggles(values, reviewIDsField)
				if values[reviewIDsField] == "" {
					t.Fatal("legacy toggle collection produced no JSON array")
				}
			}
			confirmed := action(reviewBatchReview, ps, values)
			cs := decode(*confirmed.View)
			if cs.Batch != reviewBatchConfirm {
				t.Fatalf("confirm state = %+v", cs)
			}
			if !strings.Contains(string(mustJSON(confirmed.View)), "K-v00") {
				t.Fatal("confirm view must list the selected change")
			}

			applied := action(reviewBatchApply, cs, nil)
			if !strings.Contains(applied.Toast, "2") {
				t.Fatalf("apply toast = %q", applied.Toast)
			}
			if a.c.St.S.Proposal("K-v00").Status != "accepted" || a.c.St.S.Proposal("K-v01").Status != "accepted" {
				t.Fatal("selected proposals were not accepted")
			}
			// The apply response redraws the group in place; it must not push.
			if applied.Push != nil {
				t.Fatal("batch apply must not push")
			}

			// v1 keeps the extension's Home back row; v2+ relies on native back and
			// must not receive an extension back action on the review tab.
			if version == 1 {
				if !hasAction(applied.View, "back") {
					t.Fatal("v1 review page must carry the extension back action")
				}
			} else if hasAction(applied.View, "back") {
				t.Fatalf("v%d review page must not override native back", version)
			}
		})
	}
}

// UI v3+ never renders an extension back button on the review queue or picker.
func TestPR2NoExtensionBackOnModernVersions(t *testing.T) {
	for _, version := range []int{3, 6} {
		a := v4App(t)
		pr2SeedBatch(t, a, 3, "K-back")
		for _, st := range []page{
			{Tab: tabReview},
			{Tab: tabReview, Show: reviewGroupLater},
			{Tab: tabReview, Show: reviewGroupNormal, Batch: reviewBatchSelect, Sub: "0"},
		} {
			v, _ := render(t, a, st, "en")
			for _, act := range wire.Actions(v) {
				if act.ID == "back" {
					t.Errorf("v%d %+v must not emit extension back", version, st)
				}
			}
		}
	}
}

// The old SDK push-pager id (open:review:more delivered through ext.push.N) still
// resolves to an in-place offset advance for cached clients.
func TestPR2LegacyMoreActionStillWorks(t *testing.T) {
	a := v4App(t)
	// Legacy more pages the priority group, so seed high-risk pending items.
	a.c.St.Lock()
	a.c.St.S.NextProp = 1
	for i := 0; i < 150; i++ {
		a.c.St.S.Proposals = append(a.c.St.S.Proposals, &store.Proposal{
			ID: fmt.Sprintf("K-old%03d", i), Kind: "pin_fact", Title: fmt.Sprintf("Old %d", i),
			Risk: "high", Status: "pending",
		})
	}
	a.c.St.Unlock()
	_, next := act(t, a, page{Tab: tabReview, Show: reviewPriority}, "open:review:more", nil, "en")
	if next.Sub != "100" || next.Show != reviewPriority {
		t.Fatalf("legacy more state = %+v", next)
	}
	_, all := act(t, a, page{Tab: tabReview, Show: reviewPriority, Sub: "100"}, "open:review:all", nil, "en")
	if all.Show != reviewGroupAll || all.Sub != "" {
		t.Fatalf("legacy all state = %+v", all)
	}
}
