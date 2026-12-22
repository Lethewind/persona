package main

// PR 2 review queue tests: shared classification, group counts, in-place paging,
// explicit JSON-array multi-select batch with stale/changed/partial-failure handling,
// cross-page selection merge, shown isolation and run-busy behavior.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func pr2Proposal(id, status, kind, risk string) *store.Proposal {
	return &store.Proposal{ID: id, Status: status, Kind: kind, Risk: risk, Title: "Proposal " + id}
}

// The shared classification is mutually exclusive and matches the home/card count.
func TestPR2ReviewGroupsMixedStatuses(t *testing.T) {
	a := v4App(t)
	st := a.c.St.S
	st.Proposals = []*store.Proposal{
		pr2Proposal("K-pri-kind", "pending", "portrait_fact", "low"),
		pr2Proposal("K-pri-risk", "pending", "pin_fact", "high"),
		pr2Proposal("K-norm-1", "pending", "pin_fact", "low"),
		pr2Proposal("K-norm-2", "pending", "mail_downgrade", "medium"),
		pr2Proposal("K-later-1", "later", "pin_fact", "low"),
		pr2Proposal("K-blocked-1", "blocked", "pin_fact", "low"),
		pr2Proposal("K-held-1", "held", "pin_fact", "low"),
		{ID: "K-auto-unack", Status: "auto", Acked: false, Kind: "pin_fact"},
		{ID: "K-auto-acked", Status: "auto", Acked: true, Kind: "pin_fact"},
		pr2Proposal("K-accepted", "accepted", "pin_fact", "low"),
		pr2Proposal("K-expired", "expired", "pin_fact", "low"),
	}
	g := reviewGroupsClassify(st)
	if len(g.Priority) != 2 || len(g.Normal) != 2 || len(g.Later) != 1 || len(g.Record) != 3 {
		t.Fatalf("groups = pri %d norm %d later %d record %d", len(g.Priority), len(g.Normal), len(g.Later), len(g.Record))
	}
	if len(g.All) != 8 {
		t.Fatalf("all active = %d, want 8", len(g.All))
	}
	seen := map[string]int{}
	for _, p := range g.All {
		seen[p.ID]++
	}
	for _, id := range []string{"K-pri-kind", "K-pri-risk", "K-norm-1", "K-norm-2", "K-later-1", "K-blocked-1", "K-held-1", "K-auto-unack"} {
		if seen[id] != 1 {
			t.Errorf("%s not exactly once in All", id)
		}
	}
	if seen["K-auto-acked"] != 0 || seen["K-accepted"] != 0 || seen["K-expired"] != 0 {
		t.Errorf("inactive proposals leaked into the queue: %v", seen)
	}
	// Home priority count and card use the same classification.
	if got := len(proposalPriority(st)); got != 2 {
		t.Fatalf("proposalPriority = %d, want 2", got)
	}
	card := a.todayCard(trOf("zh-Hans", ""), st, 6)
	raw, _ := json.Marshal(card)
	if !strings.Contains(string(raw), `"value":"2"`) {
		t.Fatalf("overview card must show priority 2: %s", raw)
	}
}

// Every group renders the raw totals and the later group is reachable and openable.
func TestPR2GroupSummaryAndLaterRetrieval(t *testing.T) {
	a := v4App(t)
	st := a.c.St.S
	st.NextProp = 10
	for i := 0; i < 3; i++ {
		st.Proposals = append(st.Proposals, pr2Proposal(fmt.Sprintf("K-n-%d", i), "pending", "pin_fact", "low"))
	}
	st.Proposals = append(st.Proposals, pr2UpdateProposal("K-later-x", "k-later-x"))
	st.Proposals[len(st.Proposals)-1].Status = "later"

	all, rawAll := render(t, a, page{Tab: tabReview}, "zh-Hans")
	if !strings.Contains(rawAll, "队列总计 4 条") || !strings.Contains(rawAll, "稍后 1") {
		t.Fatalf("all summary missing raw totals: %s", rawAll)
	}
	if findSegmented(all) == nil {
		t.Fatal("v6 review must draw the group segmented control")
	}
	_, rawLater := render(t, a, page{Tab: tabReview, Show: reviewGroupLater}, "zh-Hans")
	if !strings.Contains(rawLater, "K-later-x") || strings.Contains(rawLater, "K-n-0") {
		t.Fatalf("later group must contain only the shelved proposal: %s", rawLater)
	}
	// A shelved proposal can be decided again from its detail page.
	detail, _ := render(t, a, page{Tab: tabReview, Open: "K-later-x", Show: reviewGroupLater}, "zh-Hans")
	if !hasAction(detail, "accept") {
		t.Fatal("later proposal detail must still offer accept")
	}
	res, next := act(t, a, page{Tab: tabReview, Open: "K-later-x", Show: reviewGroupLater}, "accept", nil, "zh-Hans")
	if res.Toast == "" || next.Open != "" {
		t.Fatalf("later accept: toast=%q next=%+v", res.Toast, next)
	}
	if p := st.Proposal("K-later-x"); p.Status != "accepted" {
		t.Fatalf("later proposal status = %s, want accepted", p.Status)
	}
}

func findSegmented(v *wire.View) *wire.Component {
	for _, sec := range v.Sections {
		for i := range sec.Items {
			if sec.Items[i].Type == wire.ComponentSegmented {
				return &sec.Items[i]
			}
		}
	}
	return nil
}

func hasAction(v *wire.View, id string) bool {
	for _, a := range wire.Actions(v) {
		if a.ID == id {
			return true
		}
	}
	return false
}

// 450 proposals page through in place: offsets 0/100/.../400 and no pushed action.
func TestPR2InPlacePaging450NoStackGrowth(t *testing.T) {
	a := v4App(t)
	seedPR2Proposals(t, a, 450, "K-p%04d")
	s := page{Tab: tabReview}
	// Four next actions walk offsets 0 -> 100 -> 200 -> 300 -> 400.
	for wantOffset := 0; wantOffset < 400; wantOffset += 100 {
		v, _ := render(t, a, s, "en")
		if wantOffset == 0 {
			if c := findActionComponent(v, "review:next"); c == nil || c.Action.Push != nil {
				t.Fatal("first page must offer an in-place next action")
			}
		}
		res, next := act(t, a, s, "review:next", nil, "en")
		if res.Push != nil {
			t.Fatalf("paging returned a push at offset %d", wantOffset)
		}
		if next.Sub != fmt.Sprint(wantOffset+100) {
			t.Fatalf("offset after %d = %q", wantOffset, next.Sub)
		}
		s.Sub = next.Sub
	}
	// Last page has 50 items and no next button; prev walks back.
	last, _ := render(t, a, s, "en")
	if findActionComponent(last, "review:next") != nil {
		t.Fatal("last page must not show next")
	}
	if findActionComponent(last, "review:prev") == nil {
		t.Fatal("last page must show prev")
	}
	res, next := act(t, a, s, "review:prev", nil, "en")
	if next.Sub != "300" || res.Push != nil {
		t.Fatalf("prev from last = %+v push=%v", next, res.Push)
	}
}

// 1001 proposals produce 11 pages; an out-of-range offset clamps to the last page.
func TestPR2Paging1001AndClamp(t *testing.T) {
	a := v4App(t)
	seedPR2Proposals(t, a, 1001, "K-q%04d")
	w := newPager(0, 1001, reviewPageSize)
	if w.Pages != 11 || w.Offset != 0 {
		t.Fatalf("pages=%d", w.Pages)
	}
	last := newPager(9999, 1001, reviewPageSize)
	if last.Offset != 1000 || last.To != 1001 || last.Page != 11 {
		t.Fatalf("clamp window = %+v", last)
	}
	v, raw := render(t, a, page{Tab: tabReview, Sub: "9999"}, "en")
	if !strings.Contains(raw, "K-q1000") || strings.Contains(raw, "K-q0999") {
		t.Fatalf("clamped last page must show only the final item: %s", raw)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

func seedPR2Proposals(t *testing.T, a *app, n int, format string) {
	t.Helper()
	a.c.St.Lock()
	defer a.c.St.Unlock()
	// WAL records require NextProp >= 1 for an accept to persist.
	if a.c.St.S.NextProp < 1 {
		a.c.St.S.NextProp = 1
	}
	for i := 0; i < n; i++ {
		a.c.St.S.Proposals = append(a.c.St.S.Proposals, &store.Proposal{
			ID: fmt.Sprintf(format, i), Kind: "pin_fact", Title: fmt.Sprintf("Proposal %d", i), Risk: "low", Status: "pending",
		})
	}
}

func findActionComponent(v *wire.View, id string) *wire.Component {
	for _, sec := range v.Sections {
		for i := range sec.Items {
			if sec.Items[i].Action != nil && sec.Items[i].Action.ID == id {
				return &sec.Items[i]
			}
		}
	}
	return nil
}

// Shown is recorded only for rows actually drawn, including on the confirmation list.
func TestPR2ShownIsolationAcrossGroupsAndConfirmPages(t *testing.T) {
	a := v4App(t)
	st := a.c.St.S
	for i := 0; i < 120; i++ {
		st.Proposals = append(st.Proposals, &store.Proposal{ID: fmt.Sprintf("K-s%03d", i), Kind: "pin_fact", Title: "p", Status: "pending"})
	}
	st.Proposals = append(st.Proposals, &store.Proposal{ID: "K-later-only", Kind: "pin_fact", Title: "l", Status: "later"})

	render(t, a, page{Tab: tabReview}, "en")
	if st.Proposal("K-s099").Shown == "" || st.Proposal("K-s100").Shown != "" {
		t.Fatal("first 100 shown, page 2 not")
	}
	render(t, a, page{Tab: tabReview, Show: reviewGroupLater}, "en")
	if st.Proposal("K-later-only").Shown == "" {
		t.Fatal("later group row must be shown when its group is drawn")
	}

	// Batch confirmation over 105 candidates marks only the first confirmation page.
	a2 := v4App(t)
	s2 := a2.c.St.S
	for i := 0; i < 105; i++ {
		s2.Proposals = append(s2.Proposals, &store.Proposal{ID: fmt.Sprintf("K-b%03d", i), Kind: "pin_fact", Title: "b", Status: "pending", Key: fmt.Sprintf("k%d", i)})
	}
	ids := make([]string, 0, 105)
	for i := 0; i < 105; i++ {
		ids = append(ids, fmt.Sprintf("K-b%03d", i))
	}
	_, sel := pr2ConfirmWith(t, a2, ids, reviewBatchAccept, nil)
	if sel.Batch != reviewBatchConfirm || sel.BID == "" {
		t.Fatalf("confirm state = %+v", sel)
	}
	if s2.Proposal("K-b099").Shown == "" || s2.Proposal("K-b100").Shown != "" {
		t.Fatal("confirmation page 1 must mark only its 100 rows")
	}
	_, next := act(t, a2, sel, "review:confirm:next", nil, "en")
	if next.Sub != "100" {
		t.Fatalf("confirm pager sub = %q", next.Sub)
	}
	if s2.Proposal("K-b100").Shown == "" || s2.Proposal("K-b104").Shown == "" {
		t.Fatal("confirmation page 2 must mark its rows")
	}
}

// The multichoice parser is strictly the JSON array protocol: no comma splitting.
func TestPR2MultiChoiceJSONArrayParsing(t *testing.T) {
	cases := []struct {
		raw  string
		want []string
	}{
		{`["a","b"]`, []string{"a", "b"}},
		{`["a","a"," b ",""]`, []string{"a", "b"}},
		{`[]`, nil},
		{`a,b,c`, nil}, // the legacy CSV form must NOT be split
		{`["a,b"]`, []string{"a,b"}},
		{`not json`, nil},
		{``, nil},
	}
	for _, tc := range cases {
		got := parseMultiChoiceIDs(tc.raw)
		if fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("parseMultiChoiceIDs(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
	var r ext.UIRequest
	r.Values = map[string]string{reviewIDsField: `["x","y"]`}
	if got := r.Multi(reviewIDsField); len(got) != 2 || got[0] != "x" {
		t.Fatalf("UIRequest.Multi = %v", got)
	}
}

// Empty and duplicate selections never write; the user stays on the picker.
func TestPR2BatchEmptySelectionDoesNothing(t *testing.T) {
	a := v4App(t)
	seedPR2Proposals(t, a, 3, "K-e%d")
	_, s := act(t, a, page{Tab: tabReview, Show: reviewGroupNormal}, reviewBatchOpen, nil, "zh-Hans")
	res, next := act(t, a, s, reviewBatchReview, map[string]string{reviewIDsField: `[]`}, "zh-Hans")
	if !strings.Contains(res.Toast, "至少") {
		t.Fatalf("empty selection toast = %q", res.Toast)
	}
	if next.Batch != reviewBatchSelect {
		t.Fatalf("must stay on picker: %+v", next)
	}
	if a.c.St.S.Proposals[0].Status != "pending" {
		t.Fatal("empty batch wrote state")
	}
}

// Cross-page checks merge into one session and duplicates collapse.
func TestPR2BatchCrossPageSelectionMerge(t *testing.T) {
	a := v4App(t)
	seedPR2Proposals(t, a, 45, "K-m%02d")
	// Open the picker and create its session.
	_, open := act(t, a, page{Tab: tabReview, Show: reviewGroupNormal}, reviewBatchOpen, nil, "en")
	if open.Batch != reviewBatchSelect || open.BID == "" {
		t.Fatalf("open picker: %+v", open)
	}
	// Page 1: check K-m00 and K-m01, then submit the pager to page 2.
	page1 := page{Tab: tabReview, Show: reviewGroupNormal, Batch: reviewBatchSelect, BID: open.BID, Sub: "0"}
	_, p2 := act(t, a, page1, "review:batch:next", map[string]string{
		reviewIDsField: `["K-m00","K-m01"]`,
	}, "en")
	if p2.Sub != "20" {
		t.Fatalf("batch pager sub = %q", p2.Sub)
	}
	// Page 2: check K-m20 and K-m21 (the page-1 ids are absent from this field).
	_, confirm := act(t, a, p2, reviewBatchReview, map[string]string{
		reviewIDsField: `["K-m20","K-m21"]`,
	}, "en")
	sess := a.getReviewBatchCopy(confirm.BID)
	if sess == nil || len(sess.IDs) != 4 {
		t.Fatalf("merged selection = %+v", sess)
	}
	want := map[string]bool{"K-m00": true, "K-m01": true, "K-m20": true, "K-m21": true}
	for _, id := range sess.IDs {
		if !want[id] {
			t.Errorf("unexpected merged id %s", id)
		}
	}
	if confirm.Batch != reviewBatchConfirm {
		t.Fatalf("confirm step: %+v", confirm)
	}
}

// A full accept batch applies every selected proposal and reports the result.
func TestPR2BatchAcceptAppliesSelected(t *testing.T) {
	a := pr2BatchApp(t, 4)
	ids := []string{"K-ba0", "K-ba1", "K-ba2", "K-ba3"}
	_, confirm := pr2Confirm(t, a, ids, reviewBatchAccept)
	res, next := act(t, a, confirm, reviewBatchApply, nil, "zh-Hans")
	if !strings.Contains(res.Toast, "已应用 4 条") {
		t.Fatalf("toast = %q", res.Toast)
	}
	for _, id := range ids {
		if p := a.c.St.S.Proposal(id); p.Status != "accepted" {
			t.Errorf("%s status = %s", id, p.Status)
		}
	}
	if next.Batch != "" || next.Show != reviewGroupNormal || next.FB == "" {
		t.Fatalf("post-apply state = %+v", next)
	}
	fb := a.getReviewFeedback(next.FB)
	if fb == nil || fb.Applied != 4 {
		t.Fatalf("feedback = %+v", fb)
	}
}

// Dismiss batch moves proposals to rejected.
func TestPR2BatchRejectAppliesSelected(t *testing.T) {
	a := pr2BatchApp(t, 3)
	ids := []string{"K-br0", "K-br1", "K-br2"}
	_, confirm := pr2Confirm(t, a, ids, reviewBatchReject)
	res, _ := act(t, a, confirm, reviewBatchApply, nil, "en")
	if !strings.Contains(res.Toast, "Dismissed 3") {
		t.Fatalf("toast = %q", res.Toast)
	}
	for _, id := range ids {
		if p := a.c.St.S.Proposal(id); p.Status != "rejected" {
			t.Errorf("%s status = %s", id, p.Status)
		}
	}
}

// Expired (removed), changed-key and ineligible items are skipped while valid ones apply.
func TestPR2BatchStaleChangedAndPartialFailure(t *testing.T) {
	fx, err := kbsrc.LoadFixture("testdata/sample")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &app{c: &curate.Curator{Src: fx, St: st, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{}, Lang: "en"}}
	t.Cleanup(a.Close)

	good := pr2UpdateProposal("K-good", "k-good")
	bad := pr2UpdateProposal("K-bad", "k-bad")
	changed := pr2UpdateProposal("K-changed", "k-changed")
	// K-bad points at an entity absent from the fixture: its write fails while
	// K-good still applies. Set this BEFORE the snapshot so its fingerprint
	// matches and it reaches the write path as a real failure.
	st.Lock()
	st.S.NextProp = 1
	missing, _ := json.Marshal(curate.Change{Update: &wire.KBUpdateParams{Kind: "projects", ID: "does-not-exist"}})
	bad.Change = missing
	st.S.Proposals = []*store.Proposal{good, bad, changed}
	st.Unlock()

	ids := []string{"K-good", "K-bad", "K-changed", "K-gone"}
	// Snapshot the real fingerprints, then build the ticket from them.
	fp := map[string]string{}
	for _, id := range ids {
		if p := st.S.Proposal(id); p != nil {
			fp[id] = curate.ProposalFingerprint(p)
		}
	}
	_, confirm := pr2ConfirmWith(t, a, ids, reviewBatchAccept, fp)
	// Simulate the content changing after the confirmation list was drawn:
	// editing Change keeps the original Key, but the SHA-256 fingerprint moves.
	st.Lock()
	var changedCh curate.Change
	_ = json.Unmarshal(changed.Change, &changedCh)
	changedCh.PinLine = "a revised wording that changes the content"
	changed.Change, _ = json.Marshal(changedCh)
	// K-gone is removed entirely before apply.
	st.S.Proposals = []*store.Proposal{good, bad, changed}
	st.Unlock()

	res, next := act(t, a, confirm, reviewBatchApply, nil, "en")
	if !strings.Contains(res.Toast, "Applied 1") || !strings.Contains(res.Toast, "skipped 2") || !strings.Contains(res.Toast, "failed 1") {
		t.Fatalf("partial toast = %q", res.Toast)
	}
	if good.Status != "accepted" {
		t.Errorf("good status = %s", good.Status)
	}
	if bad.Status != "pending" {
		t.Errorf("failed item must stay pending, got %s", bad.Status)
	}
	if changed.Status != "pending" {
		t.Errorf("changed item must stay pending, got %s", changed.Status)
	}
	fb := a.getReviewFeedback(next.FB)
	if fb == nil || fb.Applied != 1 || fb.Stale != 2 || fb.Failed != 1 {
		t.Fatalf("feedback counts = %+v", fb)
	}
	if len(fb.Lines) != 3 {
		t.Fatalf("expected three skip/failure lines, got %v", fb.Lines)
	}
	// The result section renders without a schema error.
	v, _ := render(t, a, next, "en")
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("result view: %v", err)
	}
}

// Cancelling the picker returns to the group it was opened from.
func TestPR2BatchCancelReturnsToSourceGroup(t *testing.T) {
	a := v4App(t)
	seedPR2Proposals(t, a, 3, "K-c%d")
	_, open := act(t, a, page{Tab: tabReview, Show: reviewGroupNormal}, reviewBatchOpen, nil, "en")
	if open.ReturnGroup != reviewGroupNormal {
		t.Fatalf("open must record source group: %+v", open)
	}
	_, cancelled := act(t, a, open, reviewBatchCancel, nil, "en")
	if cancelled.Batch != "" || cancelled.Show != reviewGroupNormal || cancelled.BID != "" {
		t.Fatalf("cancel state = %+v", cancelled)
	}
	// A hand-built select state without a recorded group still lands on Normal.
	_, fallback := act(t, a, page{Tab: tabReview, Batch: reviewBatchSelect, BID: "rbs-missing"}, reviewBatchCancel, nil, "en")
	if fallback.Show != reviewGroupNormal {
		t.Fatalf("fallback cancel group = %q", fallback.Show)
	}
}

// A large failure set still renders inside the 300-item view cap: the banner
// shows a bounded number of lines plus one summary line, while all lines stay
// in the in-memory feedback object.
func TestPR2FeedbackLinesAreTruncatedForSchema(t *testing.T) {
	a := v4App(t)
	fb := &reviewFeedback{Action: reviewBatchAccept, Failed: 40}
	for i := 0; i < 40; i++ {
		fb.Lines = append(fb.Lines, fmt.Sprintf("K-f%02d failed: kb down", i))
	}
	id := a.putReviewFeedback(fb)
	v, raw := render(t, a, page{Tab: tabReview, FB: id}, "en")
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("large feedback view fails check: %v", err)
	}
	if !strings.Contains(raw, "20 more") && !strings.Contains(raw, "其余 20") {
		t.Fatalf("truncation summary missing: %s", raw)
	}
	// Count rendered per-item lines: at most the title + 20 lines + rest line.
	section := a.reviewFeedbackSection(trOf("en", ""), id)
	if len(section.Items) > 22 {
		t.Fatalf("feedback section items = %d, want <= 22", len(section.Items))
	}
	if got := a.getReviewFeedback(id); len(got.Lines) != 40 {
		t.Fatalf("memory must retain all lines, got %d", len(got.Lines))
	}
}

// During a run, read-only browsing stays available but the write batch is refused.
func TestPR2ReviewBrowsingDuringRunBatchWriteBlocked(t *testing.T) {
	fx, err := kbsrc.LoadFixture("testdata/sample")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := &gated{waiting: make(chan struct{}, 1)}
	cfg := curate.Defaults()
	cfg.AdmitAllBelowTokens = 0
	a := &app{c: &curate.Curator{Src: fx, Model: g, St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{}}}
	t.Cleanup(a.Close)
	// Seed before the run starts: seeding while the run holds the store lock would
	// block on St.Lock until the test's hold is released.
	seedPR2Proposals(t, a, 5, "K-r%d")
	ctx := context.Background()
	if _, err := a.c.RunDaily(ctx, "2026-11-03", false); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	hold := make(chan struct{})
	g.hold = hold
	g.mu.Unlock()
	if !a.start(ctx, "daily", "2026-11-04") {
		t.Fatal("the run did not start")
	}
	select {
	case <-g.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("the run never reached a model call")
	}
	for _, actID := range []string{reviewGroupAction + ":" + reviewGroupNormal, "review:next", reviewBatchOpen} {
		s := page{Tab: tabReview, Show: reviewGroupAll, Sub: "0"}
		r := &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(s), Action: actID, UIVersion: 6}}
		res, err := a.homeAction(context.Background(), r)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(res.Toast, "跑完再改") {
			t.Fatalf("read-only action %s was blocked by the busy guard", actID)
		}
		if res.View == nil {
			t.Fatalf("read-only action %s returned no view", actID)
		}
	}
	s := page{Tab: tabReview, Show: reviewGroupNormal, Batch: reviewBatchConfirm, BID: "rbs-1", BatchAct: reviewBatchAccept}
	r := &ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(s), Action: reviewBatchApply, UIVersion: 6}}
	res, err := a.homeAction(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Toast, "跑完再改") {
		t.Fatalf("batch apply during run must be blocked, toast=%q", res.Toast)
	}
	g.mu.Lock()
	g.hold = nil
	g.mu.Unlock()
	close(hold)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		running := a.running
		a.mu.Unlock()
		if running == "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ---- helpers ---------------------------------------------------------------

func pr2BatchApp(t *testing.T, n int) *app {
	t.Helper()
	a := v4App(t)
	prefix := "K-ba"
	if strings.Contains(t.Name(), "Reject") {
		prefix = "K-br"
	}
	a.c.St.Lock()
	a.c.St.S.NextProp = 1
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%s%d", prefix, i)
		p := pr2UpdateProposal(id, "k-"+id)
		a.c.St.S.Proposals = append(a.c.St.S.Proposals, p)
	}
	a.c.St.Unlock()
	return a
}

func pr2UpdateProposal(id, key string) *store.Proposal {
	n := 5
	change, _ := json.Marshal(curate.Change{Update: &wire.KBUpdateParams{Kind: "projects", ID: "atlas", Relevance: &n}})
	return &store.Proposal{ID: id, Key: key, Kind: "mail_downgrade", Risk: "low", Title: "Update atlas", Status: "pending", Change: change}
}

func pr2Confirm(t *testing.T, a *app, ids []string, action string) (string, page) {
	t.Helper()
	return pr2ConfirmWith(t, a, ids, action, nil)
}

func pr2ConfirmWith(t *testing.T, a *app, ids []string, action string, sig map[string]string) (string, page) {
	t.Helper()
	// Build the selection session and the one-shot ticket the same way
	// startBatchConfirm does. sig, when given, overrides fingerprints to model
	// a content change after the snapshot was taken.
	sess := &reviewBatchSession{IDs: uniqueIDs(ids), Pages: map[string][]string{}, SourceGroup: reviewGroupNormal}
	bid := a.putReviewBatch(sess)
	specs := make([]curate.BatchSpec, 0, len(ids))
	for _, id := range uniqueIDs(ids) {
		fp := ""
		if sig != nil {
			fp = sig[id] // test-provided fingerprint (may differ from the real one)
		} else if p := a.c.St.S.Proposal(id); p != nil {
			fp = curate.ProposalFingerprint(p)
		}
		specs = append(specs, curate.BatchSpec{ID: id, Fingerprint: fp})
	}
	tid := a.putReviewTicket(&reviewConfirmTicket{Action: action, Specs: specs})
	s := page{Tab: tabReview, Show: reviewGroupNormal, Batch: reviewBatchConfirm, BID: bid, TID: tid, BatchAct: action}
	if v := a.reviewPage(trOf("en", ""), &s, 6); v == nil {
		t.Fatal("nil confirm page")
	}
	return "", s
}
