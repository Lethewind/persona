package main

// PR 2 re-review (Astra R2) regression tests: one-shot encrypted tickets, locked
// session copies, rendered-page snapshot merges, concrete direction/target lines,
// shadow/complex exclusion, honest outcome counts, empty picker, banner length
// cap, source offset return and modern Pop-after-detail.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func pr2R2Proposal(id, kind, status string, shadow bool) *store.Proposal {
	p := pr2UpdateProposal(id, "key-"+id)
	p.Kind = kind
	p.Status = status
	p.Shadow = shadow
	return p
}

// Session tokens are random and never repeat across sessions/app restarts; the
// stored session is not exposed as a mutable pointer.
func TestPR2R2SessionTokensRandomAndCopied(t *testing.T) {
	a := v4App(t)
	id1 := a.putReviewBatch(&reviewBatchSession{IDs: []string{"K-a"}})
	id2 := a.putReviewBatch(&reviewBatchSession{IDs: []string{"K-a"}})
	if id1 == id2 || strings.HasPrefix(id1, "rbs-") && !strings.Contains(id1, "-") {
		t.Fatalf("tokens must be random/non-counter: %q %q", id1, id2)
	}
	if id1 == "rbs-1" || id2 == "rbs-2" {
		t.Fatalf("counter-style token survived: %q %q", id1, id2)
	}
	cp := a.getReviewBatchCopy(id1)
	cp.IDs[0] = "K-mutated"
	if got := a.getReviewBatchCopy(id1).IDs[0]; got != "K-a" {
		t.Fatalf("returned copy mutated the live session: %q", got)
	}
	// The stored record must be a copy of the caller's struct too.
	live := &reviewBatchSession{IDs: []string{"K-store"}}
	lid := a.putReviewBatch(live)
	live.IDs[0] = "K-caller"
	if got := a.getReviewBatchCopy(lid).IDs[0]; got != "K-store" {
		t.Fatalf("put aliased the caller's slice: %q", got)
	}
	tk := &reviewConfirmTicket{Action: reviewBatchAccept, Specs: []curate.BatchSpec{{ID: "K-tk"}}}
	tid := a.putReviewTicket(tk)
	tk.Specs[0].ID = "K-caller"
	if got := a.getReviewTicketCopy(tid).Specs[0].ID; got != "K-tk" {
		t.Fatalf("put ticket aliased the caller's specs: %q", got)
	}
}

// Tickets are one-shot: the first consume wins, the duplicate is rejected.
func TestPR2R2TicketOneShot(t *testing.T) {
	a := v4App(t)
	tid := a.putReviewTicket(&reviewConfirmTicket{Action: reviewBatchAccept, Specs: []curate.BatchSpec{{ID: "K-1"}}})
	if a.consumeReviewTicket(tid) == nil {
		t.Fatal("first consume must return the ticket")
	}
	if a.consumeReviewTicket(tid) != nil {
		t.Fatal("second consume must fail (one-shot)")
	}
	if a.consumeReviewTicket("rbt-missing") != nil {
		t.Fatal("missing ticket must be nil")
	}
}

// Concurrent readers/writers of sessions and tickets must not race.
func TestPR2R2SessionConcurrentAccess(t *testing.T) {
	a := v4App(t)
	bid := a.putReviewBatch(&reviewBatchSession{})
	tid := a.putReviewTicket(&reviewConfirmTicket{Action: reviewBatchAccept})
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(4)
		go func() { defer wg.Done(); _ = a.getReviewBatchCopy(bid) }()
		go func() {
			defer wg.Done()
			a.updateReviewBatch(bid, func(s *reviewBatchSession) { s.IDs = append(s.IDs, "K-x") })
		}()
		go func() { defer wg.Done(); _ = a.getReviewTicketCopy(tid) }()
		go func() {
			defer wg.Done()
			a.putReviewFeedback(&reviewFeedback{Action: reviewBatchAccept})
		}()
	}
	wg.Wait()
}

// Cross-page merge only replaces the exact ids rendered on the submitted page.
// When the queue moves between render and submit, ids that disappeared are not
// treated as "unchecked" (they are simply absent from the rendered snapshot).
func TestPR2R2MergeUsesRenderedPageSnapshot(t *testing.T) {
	a := v4App(t)
	seedPR2Proposals(t, a, 45, "K-pg%02d")
	_, open := act(t, a, page{Tab: tabReview, Show: reviewGroupNormal}, reviewBatchOpen, nil, "en")
	// Render page 1 to record its snapshot.
	render(t, a, page{Tab: tabReview, Show: reviewGroupNormal, Batch: reviewBatchSelect, BID: open.BID, Sub: "0"}, "en")
	// User checks K-pg00 on page 1 and pages forward with the submit.
	_, p2 := act(t, a, page{Tab: tabReview, Show: reviewGroupNormal, Batch: reviewBatchSelect, BID: open.BID, Sub: "0"},
		"review:batch:next", map[string]string{reviewIDsField: `["K-pg00"]`}, "en")
	if p2.Sub != "20" {
		t.Fatalf("sub = %q", p2.Sub)
	}
	sess := a.getReviewBatchCopy(open.BID)
	if len(sess.IDs) != 1 || sess.IDs[0] != "K-pg00" {
		t.Fatalf("page1 selection = %v", sess.IDs)
	}
	// Render page 2 snapshot, then submit an empty selection (user unchecked
	// everything visible on page 2). Page-1 K-pg00 must survive.
	render(t, a, p2, "en")
	_, p3 := act(t, a, p2, "review:batch:next", map[string]string{reviewIDsField: `[]`}, "en")
	_ = p3
	sess = a.getReviewBatchCopy(open.BID)
	if len(sess.IDs) != 1 || sess.IDs[0] != "K-pg00" {
		t.Fatalf("other page selection lost: %v", sess.IDs)
	}
}

// A submit containing ids that were never rendered on that page must not add
// them (defense against hand-crafted/stale values).
func TestPR2R2MergeRejectsIDsOutsideRenderedPage(t *testing.T) {
	a := v4App(t)
	seedPR2Proposals(t, a, 25, "K-out%02d")
	_, open := act(t, a, page{Tab: tabReview, Show: reviewGroupNormal}, reviewBatchOpen, nil, "en")
	render(t, a, page{Tab: tabReview, Show: reviewGroupNormal, Batch: reviewBatchSelect, BID: open.BID, Sub: "0"}, "en")
	_, _ = act(t, a, page{Tab: tabReview, Show: reviewGroupNormal, Batch: reviewBatchSelect, BID: open.BID, Sub: "0"},
		reviewBatchReview, map[string]string{reviewIDsField: `["K-out00","K-out99"]`}, "en")
	sess := a.getReviewBatchCopy(open.BID)
	if len(sess.IDs) != 1 || sess.IDs[0] != "K-out00" {
		t.Fatalf("only rendered id may be selected: %v", sess.IDs)
	}
}

// The picker and confirmation lines state direction and target; a profile
// withdrawal must never appear as a plain "write" in the normal batch set.
func TestPR2R2WithdrawProfileExcludedAndWorded(t *testing.T) {
	a := v4App(t)
	st := a.c.St.S
	a.c.St.Lock()
	st.NextProp = 1
	withdraw := pr2R2Proposal("K-prof-out", "person_card", "pending", false)
	withdraw.Target = "people/person-9"
	ch := curate.Change{Update: &wire.KBUpdateParams{Kind: "people", ID: "person-9"}}
	raw, _ := json.Marshal(ch)
	withdraw.Change = raw
	write := pr2R2Proposal("K-prof-in", "person_card", "pending", false)
	write.Target = "people/person-8"
	ch2 := curate.Change{Update: &wire.KBUpdateParams{Kind: "people", ID: "person-8"},
		Profile: &kbsrc.PersonProfile{Facts: []kbsrc.ProfileItem{{Text: "uses the lake road"}}}}
	raw2, _ := json.Marshal(ch2)
	write.Change = raw2
	remove := pr2R2Proposal("K-members", "remove_members", "pending", false)
	remove.Target = "projects/atlas"
	rmCh, _ := json.Marshal(curate.Change{Update: &wire.KBUpdateParams{Kind: "projects", ID: "atlas", RemovePeople: []string{"p1"}}})
	remove.Change = rmCh
	st.Proposals = []*store.Proposal{withdraw, write, remove}
	a.c.St.Unlock()

	if batchCandidate(withdraw) || batchCandidate(write) || batchCandidate(remove) {
		t.Fatal("person_card and remove_members must be excluded from normal batch candidates")
	}
	if reason := batchExcludedReason(withdraw); reason != "complex" {
		t.Fatalf("withdraw profile reason = %q, want complex", reason)
	}
	tEn := trOf("en", "")
	if got := proposalDirection(tEn, withdraw); !strings.Contains(got, "Withdraw") {
		t.Fatalf("withdraw direction = %q", got)
	}
	if got := proposalDirection(tEn, write); !strings.Contains(got, "Write") {
		t.Fatalf("write direction = %q", got)
	}
	if got := proposalDirection(tEn, remove); !strings.Contains(got, "Remove") {
		t.Fatalf("remove direction = %q", got)
	}
	// The rendered normal group offers no batch picker while only complex items exist.
	_, groupRaw := render(t, a, page{Tab: tabReview, Show: reviewGroupNormal}, "en")
	if strings.Contains(groupRaw, "Select several") {
		t.Fatalf("batch open button must be absent with no candidates: %s", groupRaw)
	}
	// And even a hand-built select page is an empty state, never a zero-choice field.
	sel, selRaw := render(t, a, page{Tab: tabReview, Show: reviewGroupNormal, Batch: reviewBatchSelect}, "en")
	if err := wire.CheckView(sel); err != nil {
		t.Fatalf("empty picker fails view check: %v", err)
	}
	if strings.Contains(selRaw, `"kind":"multichoice"`) {
		t.Fatal("empty picker must not emit a multichoice field")
	}
}

// Shadow KB proposals are excluded from the batch picker.
func TestPR2R2ShadowKBExcludedFromBatch(t *testing.T) {
	a := v4App(t)
	p := pr2R2Proposal("K-sh", "pin_fact", "pending", true)
	a.c.St.Lock()
	a.c.St.S.Proposals = []*store.Proposal{p}
	a.c.St.Unlock()
	if batchCandidate(p) {
		t.Fatal("shadow KB proposal must not be a batch candidate")
	}
	if reason := batchExcludedReason(p); reason != "shadow" {
		t.Fatalf("reason = %q want shadow", reason)
	}
}

// The failure banner caps every line at 2000 runes even when err.Error() is huge.
func TestPR2R2FeedbackLinesCappedAt2000Runes(t *testing.T) {
	a := v4App(t)
	long := strings.Repeat("错", 5000)
	fb := &reviewFeedback{Action: reviewBatchAccept, Failed: 1, Lines: []string{"K-x failed: " + long}}
	id := a.putReviewFeedback(fb)
	v, _ := render(t, a, page{Tab: tabReview, FB: id}, "en")
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("long error banner fails check: %v", err)
	}
	for _, sec := range v.Sections {
		for _, c := range sec.Items {
			if n := len([]rune(c.Text)); n > wire.StringMost {
				t.Fatalf("component text %d runes exceeds %d", n, wire.StringMost)
			}
		}
	}
}

// Cancel/finish returns to the source offset, not page one.
func TestPR2R2ReturnsToSourceOffset(t *testing.T) {
	a := v4App(t)
	seedPR2Proposals(t, a, 250, "K-src%04d")
	// Open from normal group at offset 200 (page 3).
	_, open := act(t, a, page{Tab: tabReview, Show: reviewGroupNormal, Sub: "200"}, reviewBatchOpen, nil, "en")
	if open.BaseSub != "200" {
		t.Fatalf("base sub = %q", open.BaseSub)
	}
	_, cancelled := act(t, a, open, reviewBatchCancel, nil, "en")
	if cancelled.Show != reviewGroupNormal || cancelled.Sub != "200" {
		t.Fatalf("cancel must return to offset 200, got show=%s sub=%q", cancelled.Show, cancelled.Sub)
	}
}

// After a successful batch the source offset is restored (clamped by the pager
// only at render time; the state carries the original offset).
func TestPR2R2ApplyReturnsToSourceOffset(t *testing.T) {
	a := pr2BatchApp(t, 4)
	ids := []string{"K-ba0", "K-ba1"}
	_, confirm := pr2Confirm(t, a, ids, reviewBatchAccept)
	// Simulate opening from offset 100.
	confirm.Show = reviewGroupNormal
	confirm.BaseSub = "100"
	_, next := act(t, a, confirm, reviewBatchApply, nil, "zh-Hans")
	if next.Sub != "100" {
		t.Fatalf("post-apply sub = %q want 100", next.Sub)
	}
}

// Paging inside the picker and reaching confirm must not overwrite the source
// list offset captured at open: cancel after "back to edit" returns to offset
// 200, not to the picker page the user was on.
func TestPR2R2ConfirmKeepsSourceOffsetAcrossPickerPages(t *testing.T) {
	a := v4App(t)
	seedPR2Proposals(t, a, 250, "K-off%04d")
	_, open := act(t, a, page{Tab: tabReview, Show: reviewGroupNormal, Sub: "200"}, reviewBatchOpen, nil, "en")
	if open.BaseSub != "200" {
		t.Fatalf("open BaseSub = %q", open.BaseSub)
	}
	// Move the picker to its second page with a selection.
	_, p2 := act(t, a, open, "review:batch:next", map[string]string{reviewIDsField: `["K-off0000"]`}, "en")
	if p2.Sub != "20" {
		t.Fatalf("picker sub = %q want 20", p2.Sub)
	}
	_, confirm := act(t, a, p2, reviewBatchReview, map[string]string{reviewIDsField: `["K-off0000"]`}, "en")
	if confirm.BaseSub != "200" {
		t.Fatalf("confirm BaseSub must stay the source 200, got %q", confirm.BaseSub)
	}
	// Back to the picker, then cancel: still returns to the source offset.
	_, picker := act(t, a, confirm, reviewBatchBack, nil, "en")
	if picker.Sub != "20" {
		t.Fatalf("back-to-edit should restore picker page 20, got %q", picker.Sub)
	}
	_, cancelled := act(t, a, picker, reviewBatchCancel, nil, "en")
	if cancelled.Show != reviewGroupNormal || cancelled.Sub != "200" {
		t.Fatalf("cancel must return to source offset 200, got show=%s sub=%q", cancelled.Show, cancelled.Sub)
	}
}

// v3+ terminal detail decision returns Pop=true; v1/v2 return a normal view
// (the SDK rewrites Pop for old clients, but the extension result itself must
// follow the version rule).
func TestPR2R2DetailDecisionPopsOnModernVersions(t *testing.T) {
	for _, version := range []int{3, 4, 6} {
		a := v4App(t)
		p := pr2UpdateProposal("K-pop", "k-pop")
		a.c.St.Lock()
		a.c.St.S.NextProp = 1
		a.c.St.S.Proposals = []*store.Proposal{p}
		a.c.St.Unlock()
		r := &ext.UIRequest{UIParams: wire.UIParams{
			State: ext.EncodeState(page{Tab: tabReview, Open: "K-pop"}), Action: "accept", UIVersion: version, Locale: "en",
		}}
		res, err := a.homeAction(context.Background(), r)
		if err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if !res.Pop {
			t.Fatalf("v%d detail accept must set Pop=true", version)
		}
		if res.View != nil {
			t.Fatalf("v%d Pop result should not carry a redundant view", version)
		}
	}
	for _, version := range []int{1, 2} {
		a := v4App(t)
		p := pr2UpdateProposal("K-pop-old", "k-pop-old")
		a.c.St.Lock()
		a.c.St.S.NextProp = 1
		a.c.St.S.Proposals = []*store.Proposal{p}
		a.c.St.Unlock()
		r := &ext.UIRequest{UIParams: wire.UIParams{
			State: ext.EncodeState(page{Tab: tabReview, Open: "K-pop-old"}), Action: "accept", UIVersion: version, Locale: "en",
		}}
		res, err := a.homeAction(context.Background(), r)
		if err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		if res.Pop {
			t.Fatalf("v%d must not request native Pop", version)
		}
		if res.View == nil {
			t.Fatalf("v%d must redraw in place", version)
		}
	}
}

// Replaying the same apply twice is rejected the second time.
func TestPR2R2DuplicateApplyRejected(t *testing.T) {
	a := v4App(t)
	a.c.St.Lock()
	a.c.St.S.NextProp = 1
	for i := 0; i < 2; i++ {
		id := fmt.Sprintf("K-dup%d", i)
		a.c.St.S.Proposals = append(a.c.St.S.Proposals, pr2UpdateProposal(id, "k-"+id))
	}
	a.c.St.Unlock()
	ids := []string{"K-dup0", "K-dup1"}
	_, confirm := pr2Confirm(t, a, ids, reviewBatchAccept)
	res1, _ := act(t, a, confirm, reviewBatchApply, nil, "en")
	if !strings.Contains(res1.Toast, "Applied 2") {
		t.Fatalf("first apply = %q", res1.Toast)
	}
	// Replay the identical state/ticket. The ticket was consumed.
	res2, _ := act(t, a, confirm, reviewBatchApply, nil, "en")
	if strings.Contains(res2.Toast, "Applied") {
		t.Fatalf("duplicate apply must not apply again: %q", res2.Toast)
	}
}

// Queue deletion/shift between pages: checks on the rendered page 1 survive a
// later queue move, the shifted page 2 snapshot is the new content, drift is
// surfaced on both picker and confirm, and an item removed after capture is
// counted as skipped rather than applied.
func TestPR2R2QueueDeleteOrShiftKeepsOtherPageChecks(t *testing.T) {
	a := v4App(t)
	a.c.St.Lock()
	a.c.St.S.NextProp = 1
	for i := 0; i < 45; i++ {
		id := fmt.Sprintf("K-drift%02d", i)
		a.c.St.S.Proposals = append(a.c.St.S.Proposals, pr2UpdateProposal(id, "k-"+id))
	}
	a.c.St.Unlock()

	_, open := act(t, a, page{Tab: tabReview, Show: reviewGroupNormal}, reviewBatchOpen, nil, "en")
	if open.BID == "" {
		t.Fatal("open must return a batch session id")
	}
	// Render page 1 and record its actual 20 ids.
	v1, _ := render(t, a, page{Tab: tabReview, Show: reviewGroupNormal, Batch: reviewBatchSelect, BID: open.BID, Sub: "0"}, "en")
	ids1 := pr2ChoiceValues(v1)
	if len(ids1) != reviewBatchPageSize || ids1[0] != "K-drift00" || ids1[19] != "K-drift19" {
		t.Fatalf("page1 snapshot = %v", ids1)
	}
	// Check K-drift00 and move to page 2.
	_, p2 := act(t, a, page{Tab: tabReview, Show: reviewGroupNormal, Batch: reviewBatchSelect, BID: open.BID, Sub: "0"},
		"review:batch:next", map[string]string{reviewIDsField: `["K-drift00"]`}, "en")
	if p2.Sub != "20" {
		t.Fatalf("sub = %q want 20", p2.Sub)
	}

	// Another path removes five items from the first page and five from the
	// second page, shifting every later row.
	pr2RemoveProposals(a,
		"K-drift01", "K-drift02", "K-drift03", "K-drift04", "K-drift05",
		"K-drift30", "K-drift31", "K-drift32", "K-drift33", "K-drift34")

	// Rendering page 2 against the moved queue records the shifted page snapshot.
	v2, _ := render(t, a, p2, "en")
	ids2 := pr2ChoiceValues(v2)
	if len(ids2) != 15 { // 35 candidates remain; offset 20 -> 15 rows
		t.Fatalf("shifted page2 rows = %d (%v)", len(ids2), ids2)
	}
	if !containsString(ids2, "K-drift25") || containsString(ids2, "K-drift30") {
		t.Fatalf("shifted page2 must show moved rows and not deleted ones: %v", ids2)
	}
	if !pr2ViewHasText(v2, "The list changed while selecting") {
		t.Fatal("picker must show the queue-drift warning after a deletion/shift")
	}

	// Submit the freshly seen page 2 with K-drift25 checked. The page-1 check
	// K-drift00 must survive; deleted ids must not be resurrected.
	_, confirm := act(t, a, p2, reviewBatchReview, map[string]string{reviewIDsField: `["K-drift25"]`}, "en")
	if confirm.TID == "" || confirm.Batch != reviewBatchConfirm {
		t.Fatalf("confirm state = %+v", confirm)
	}
	sess := a.getReviewBatchCopy(open.BID)
	if len(sess.IDs) != 2 || !containsString(sess.IDs, "K-drift00") || !containsString(sess.IDs, "K-drift25") {
		t.Fatalf("cross-page selection after shift = %v", sess.IDs)
	}
	if sess.QueueDrifted != true {
		t.Fatal("session must remember drift")
	}
	tk := a.getReviewTicketCopy(confirm.TID)
	if tk == nil || !tk.Drift {
		t.Fatal("confirm ticket must carry the drift flag")
	}
	if len(tk.Specs) != 2 {
		t.Fatalf("ticket specs = %+v", tk.Specs)
	}

	vc, _ := render(t, a, confirm, "en")
	if !pr2ViewHasText(vc, "The queue changed while selecting") {
		t.Fatal("confirmation page must show the drift warning")
	}

	// K-drift00 is removed by another path after the fingerprint snapshot. It must
	// be reported skipped (gone), never counted as applied; K-drift25 lands.
	pr2RemoveProposals(a, "K-drift00")
	res, _ := act(t, a, confirm, reviewBatchApply, nil, "en")
	if !strings.Contains(res.Toast, "Applied 1") || !strings.Contains(res.Toast, "skipped 1") {
		t.Fatalf("toast = %q want Applied 1 / skipped 1", res.Toast)
	}
	if p := a.c.St.S.Proposal("K-drift25"); p == nil || p.Status != "accepted" {
		t.Fatalf("K-drift25 must be accepted, got %+v", p)
	}
	if p := a.c.St.S.Proposal("K-drift00"); p != nil {
		t.Fatal("K-drift00 must stay gone")
	}
}

// An aged confirmation ticket is rejected on apply and the confirm page shows
// the expiry warning without an apply button; the proposals stay pending.
func TestPR2R2ExpiredTicketRejected(t *testing.T) {
	a := v4App(t)
	ids := []string{"K-exp0", "K-exp1"}
	a.c.St.Lock()
	a.c.St.S.NextProp = 1
	for _, id := range ids {
		a.c.St.S.Proposals = append(a.c.St.S.Proposals, pr2UpdateProposal(id, "k-"+id))
	}
	a.c.St.Unlock()
	_, confirm := pr2Confirm(t, a, ids, reviewBatchAccept)
	// Age the ticket beyond the TTL inside the lock (same package test).
	a.reviewBatchMu.Lock()
	if tk := a.reviewTickets[confirm.TID]; tk != nil {
		tk.CreatedAt = time.Now().Add(-(reviewTicketTTL + time.Minute))
	}
	a.reviewBatchMu.Unlock()

	v, _ := render(t, a, confirm, "en")
	if pr2ViewHasAction(v, reviewBatchApply) {
		t.Fatal("expired confirm page must not render the apply button")
	}
	if !pr2ViewHasText(v, "snapshot expired") {
		t.Fatal("expired confirm page must state the snapshot expired")
	}
	res, _ := act(t, a, confirm, reviewBatchApply, nil, "en")
	if !strings.Contains(res.Toast, "too old") && !strings.Contains(res.Toast, "expired") {
		t.Fatalf("aged ticket apply = %q", res.Toast)
	}
	for _, id := range ids {
		if p := a.c.St.S.Proposal(id); p == nil || p.Status != "pending" {
			t.Fatalf("expired ticket must not decide %s: %+v", id, p)
		}
	}
	// Consume happened on the rejected apply: a replay finds no ticket.
	res2, _ := act(t, a, confirm, reviewBatchApply, nil, "en")
	if strings.Contains(res2.Toast, "Applied") {
		t.Fatalf("replay after expiry rejection must not apply: %q", res2.Toast)
	}
}

func pr2ViewHasAction(v *wire.View, actionID string) bool {
	return findActionComponent(v, actionID) != nil
}

func pr2ChoiceValues(v *wire.View) []string {
	for _, sec := range v.Sections {
		for _, c := range sec.Items {
			if c.Name == reviewIDsField {
				out := make([]string, 0, len(c.Choices))
				for _, ch := range c.Choices {
					out = append(out, ch.Value)
				}
				return out
			}
		}
	}
	return nil
}

func pr2ViewHasText(v *wire.View, want string) bool {
	for _, sec := range v.Sections {
		for _, c := range sec.Items {
			if strings.Contains(c.Text, want) {
				return true
			}
		}
	}
	return false
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func pr2RemoveProposals(a *app, ids ...string) {
	drop := make(map[string]bool, len(ids))
	for _, id := range ids {
		drop[id] = true
	}
	a.c.St.Lock()
	defer a.c.St.Unlock()
	kept := make([]*store.Proposal, 0, len(a.c.St.S.Proposals))
	for _, p := range a.c.St.S.Proposals {
		if !drop[p.ID] {
			kept = append(kept, p)
		}
	}
	a.c.St.S.Proposals = kept
}
