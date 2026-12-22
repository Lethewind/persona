package main

// PR 2 re-review (Astra R2), P2-8: a five-version (v1/v2/v3/v4/v6) SDK round-trip
// matrix that starts from the home view's actually rendered navigation control,
// walks group switch -> picker -> real choice -> cross-page merge -> confirm ->
// apply through the real SDK host.
//
// The persona hub (not the SDK test host) owns the v6 downgrade and CollectValues
// pass. For every version below 6 the multichoice is drawn as one toggle per
// choice and comes back as ~<name>.<base64url(value)> keys; the helper below
// reproduces server/internal/extension/ui_v6.go CollectValues exactly (sort,
// compact/dedupe, all-off -> "[]"). v6 sends the JSON array natively.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// pr2HostCollectValues mirrors extension.CollectValues for the single multichoice
// name used by the batch picker, including sort/dedupe/all-off semantics.
func pr2HostCollectValues(values map[string]string, name string) map[string]string {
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
	sort.Strings(chosen)
	chosen = compactSorted(chosen)
	raw, _ := json.Marshal(chosen)
	if len(chosen) == 0 {
		raw = []byte("[]") // the host initializes the chosen slice and marshals []
	}
	out[name] = string(raw)
	return out
}

func compactSorted(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := in[:1]
	for _, x := range in[1:] {
		if x != out[len(out)-1] {
			out = append(out, x)
		}
	}
	return out
}

func pr2ToggleValues(name string, ids []string) map[string]string {
	vals := map[string]string{}
	for _, id := range ids {
		vals["~"+name+"."+base64.RawURLEncoding.EncodeToString([]byte(id))] = "true"
	}
	return vals
}

type pr2Matrix struct {
	t       *testing.T
	h       *exttest.Host
	version int
	params  wire.UIParams
}

func pr2MatrixHost(t *testing.T, a *app, version int) *pr2Matrix {
	t.Helper()
	h := pr1Host(t, a)
	return &pr2Matrix{t: t, h: h, version: version, params: wire.UIParams{
		Contribution: "enkeep-memory", Placement: wire.PlacementNavPage, Size: wire.SizeFull,
		Locale: "en", UIVersion: version,
	}}
}

func (m *pr2Matrix) render(st page) wire.View {
	m.t.Helper()
	m.params.State = ext.EncodeState(st)
	var v wire.View
	if err := m.h.Call("ui.render", m.params, &v); err != nil {
		m.t.Fatalf("v%d render: %v", m.version, err)
	}
	return v
}

func (m *pr2Matrix) action(id string, st page, values map[string]string) wire.ActionResult {
	m.t.Helper()
	m.params.State = ext.EncodeState(st)
	m.params.Action = id
	m.params.Values = values
	var res wire.ActionResult
	if err := m.h.Call("ui.action", m.params, &res); err != nil {
		m.t.Fatalf("v%d action %s: %v", m.version, id, err)
	}
	if res.View == nil || res.Push != nil || res.Pop {
		m.t.Fatalf("v%d %s did not redraw in place: %+v", m.version, id, res)
	}
	if m.version >= 3 && hasAction(res.View, "back") {
		m.t.Fatalf("v%d extension back on %s", m.version, id)
	}
	m.params.Action, m.params.Values = "", nil
	return res
}

func pr2DecodeState(t *testing.T, v wire.View) page {
	t.Helper()
	var s page
	if err := json.Unmarshal([]byte(v.State), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// pr2EnterReviewFromHome drives the actual navigation control rendered on the
// home view. v1 has no tab bar: its legacy home link is a push row whose id the
// SDK rewrote to an ext.push.N action. v2+ render a Tabs bar whose action id and
// tab value are read from the view itself rather than hard-coded.
func (m *pr2Matrix) enterReviewFromHome() (wire.View, page) {
	home := m.render(page{Tab: tabStart})
	state := pr2DecodeState(m.t, home)
	if m.version == 1 {
		// Fit removes the segmented control produced from Tabs on v1.
		for _, sec := range home.Sections {
			for _, item := range sec.Items {
				if item.Type != wire.ComponentRow || item.Title != "Review" {
					continue
				}
				if item.Action == nil || !strings.HasPrefix(item.Action.ID, "ext.push.") {
					m.t.Fatalf("missing legacy SDK push: %+v", item)
				}
				res := m.action(item.Action.ID, state, nil)
				return *res.View, pr2DecodeState(m.t, *res.View)
			}
		}
		m.t.Fatal("v1 missing legacy Review row")
	} else if home.Tabs != nil {
		for _, tab := range home.Tabs.Items {
			if tab.Value == tabReview {
				res := m.action(home.Tabs.Action.ID, state, map[string]string{home.Tabs.Name: tab.Value})
				return *res.View, pr2DecodeState(m.t, *res.View)
			}
		}
	}
	m.t.Fatalf("v%d missing Review navigation", m.version)
	return wire.View{}, page{}
}

// Click only controls present in this response. In particular, changing pages
// must submit the current field and must never push a new view.
func (m *pr2Matrix) click(v *wire.View, id string, values map[string]string) wire.ActionResult {
	m.t.Helper()
	item := findActionComponent(v, id)
	if item == nil || item.Action.Push != nil || (values != nil && !item.Action.Submit) {
		m.t.Fatalf("missing or invalid control %q: %+v", id, item)
	}
	return m.action(item.Action.ID, pr2DecodeState(m.t, *v), values)
}

func (m *pr2Matrix) checkFirst(v *wire.View, wantCount int, wantID string) map[string]string {
	m.t.Helper()
	ids := pr2ChoiceValues(v)
	if len(ids) != wantCount || ids[0] != wantID {
		m.t.Fatalf("wrong picker page: %v", ids)
	}
	if m.version >= 6 {
		return pr2Checks(ids[0])
	}
	toggles := pr2ToggleValues(reviewIDsField, ids)
	for _, id := range ids[1:] {
		toggles["~"+reviewIDsField+"."+base64.RawURLEncoding.EncodeToString([]byte(id))] = "false"
	}
	return pr2HostCollectValues(toggles, reviewIDsField)
}

func TestPR2R2SDKMatrixFiveVersionsFromHome(t *testing.T) {
	for _, version := range []int{1, 2, 3, 4, 6} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			a := v4App(t)
			pr2SeedBatch(t, a, 25, "K-mx")
			m := pr2MatrixHost(t, a, version)
			review, rs := m.enterReviewFromHome()
			if rs.Tab != tabReview || rs.Show != "" {
				t.Fatalf("home did not open full Review: %+v", rs)
			}
			var normal wire.ActionResult
			if version == 1 {
				normal = m.click(&review, reviewGroupAction+":"+reviewGroupNormal, nil)
			} else {
				group := findSegmented(&review)
				if group == nil || group.Action == nil || group.Action.ID != reviewGroupAction {
					t.Fatal("missing group control")
				}
				normal = m.action(group.Action.ID, rs, map[string]string{group.Name: reviewGroupNormal})
			}
			if ns := pr2DecodeState(t, *normal.View); ns.Show != reviewGroupNormal || ns.Sub != "" {
				t.Fatalf("normal: %+v", ns)
			}
			first := m.click(normal.View, reviewBatchOpen, nil)
			second := m.click(first.View, "review:batch:next", m.checkFirst(first.View, 20, "K-mx00"))
			if ps := pr2DecodeState(t, *second.View); ps.Sub != "20" || ps.Batch != reviewBatchSelect {
				t.Fatalf("second page: %+v", ps)
			}
			confirmed := m.click(second.View, reviewBatchReview, m.checkFirst(second.View, 5, "K-mx20"))
			cs := pr2DecodeState(t, *confirmed.View)
			tk := a.getReviewTicketCopy(cs.TID)
			if cs.Batch != reviewBatchConfirm || tk == nil || len(tk.Specs) != 2 || tk.Specs[0].ID != "K-mx00" || tk.Specs[1].ID != "K-mx20" {
				t.Fatalf("wrong ticket: %+v", tk)
			}
			body := string(mustJSON(confirmed.View))
			if !strings.Contains(body, "K-mx00") || !strings.Contains(body, "K-mx20") {
				t.Fatal("confirmation missing cross-page selection")
			}
			applied := m.click(confirmed.View, reviewBatchApply, nil)
			if !strings.Contains(applied.Toast, "Applied 2; skipped 0; blocked 0; failed 0") {
				t.Fatal(applied.Toast)
			}
			if next := pr2DecodeState(t, *applied.View); next.Show != reviewGroupNormal || next.Sub != "0" || next.Batch != "" {
				t.Fatalf("wrong return page: %+v", next)
			}
			for i := range 25 {
				id := fmt.Sprintf("K-mx%02d", i)
				want := "pending"
				if i == 0 || i == 20 {
					want = "accepted"
				}
				if p := a.c.St.S.Proposal(id); p == nil || p.Status != want {
					t.Fatalf("%s = %+v, want %s", id, p, want)
				}
			}
			if version == 1 {
				back := m.click(applied.View, "back", nil)
				if pr2DecodeState(t, *back.View).Tab != tabStart {
					t.Fatal("v1 back did not return home")
				}
			} else if version == 2 {
				tabs := applied.View.Tabs
				if tabs == nil {
					t.Fatal("missing v2 home segment source")
				}
				back := m.action(tabs.Action.ID, pr2DecodeState(t, *applied.View), map[string]string{tabs.Name: tabStart})
				if pr2DecodeState(t, *back.View).Tab != tabStart {
					t.Fatal("v2 did not return home")
				}
			}
		})
	}
}

// The hub CollectValues all-off rule yields an explicit empty JSON array, which
// the extension must treat as "no selection" rather than a missing field.
func TestPR2R2CollectValuesAllOffAndDedupe(t *testing.T) {
	// All toggles false -> "[]".
	vals := map[string]string{
		"~review_ids." + base64.RawURLEncoding.EncodeToString([]byte("K-a")): "false",
	}
	got := pr2HostCollectValues(vals, reviewIDsField)
	if got[reviewIDsField] != "[]" {
		t.Fatalf("all-off = %q, want []", got[reviewIDsField])
	}
	// Duplicate + unsorted true keys are sorted and compacted.
	rawA := base64.RawURLEncoding.EncodeToString([]byte("K-a"))
	rawB := base64.RawURLEncoding.EncodeToString([]byte("K-b"))
	dup := map[string]string{
		"~review_ids." + rawB: "true",
		"~review_ids." + rawA: "true",
		"~review_ids." + rawB: "true",
	}
	got = pr2HostCollectValues(dup, reviewIDsField)
	if got[reviewIDsField] != `["K-a","K-b"]` {
		t.Fatalf("dedupe/sort = %q", got[reviewIDsField])
	}
}
