package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func pr2Picker(t *testing.T, n int) (*app, page) {
	t.Helper()
	a := v4App(t)
	pr2SeedBatch(t, a, n, "K-r")
	_, s := act(t, a, page{Tab: tabReview, Show: reviewGroupNormal}, reviewBatchOpen, nil, "en")
	return a, s
}

func pr2Checks(ids ...string) map[string]string {
	raw, _ := json.Marshal(ids)
	return map[string]string{reviewIDsField: string(raw)}
}

func TestPR2R3ConfirmCancelledOrEvicted(t *testing.T) {
	for _, mode := range []string{"cancel", "evict", "concurrent"} {
		t.Run(mode, func(t *testing.T) {
			a, s := pr2Picker(t, 2)
			pr2RemoveProposals(a, "K-r01")
			old := s.BID
			done := make(chan struct{})
			go func() {
				defer close(done)
				if mode == "evict" {
					for range reviewBatchSessionCap {
						a.putReviewBatch(&reviewBatchSession{})
					}
				} else {
					a.dropReviewBatch(old)
				}
			}()
			if mode != "concurrent" {
				<-done
			}
			req := &ext.UIRequest{UIParams: wire.UIParams{Values: pr2Checks("K-r00")}}
			msg, handled, err := a.startBatchConfirm(&s, req, reviewBatchReview, trOf("en", ""))
			<-done
			if err != nil || !handled || a.getReviewBatchCopy(old) != nil {
				t.Fatalf("invalid cancel: %v, %s", err, msg)
			}
			if mode == "concurrent" && s.TID != "" {
				// Confirmation won the lock before cancellation.
				if tk := a.getReviewTicketCopy(s.TID); tk == nil || !tk.Drift {
					t.Fatalf("bad ticket: %+v", tk)
				}
				return
			}
			if s.TID != "" || s.BID != "" || !strings.Contains(msg, "select again") {
				t.Fatalf("lost session was reused: %+v %q", s, msg)
			}
			v, _ := render(t, a, s, "en")
			if !hasAction(v, reviewBatchOpen) || hasAction(v, reviewBatchApply) {
				t.Fatal("cannot restart selection")
			}
		})
	}
}

func TestPR2R3ShrinkDeselect(t *testing.T) {
	a, s := pr2Picker(t, 25)
	_, second := act(t, a, s, "review:batch:next", pr2Checks("K-r00"), "en")
	_, confirm := act(t, a, second, reviewBatchReview, pr2Checks("K-r20"), "en")
	if tk := a.getReviewTicketCopy(confirm.TID); tk == nil || len(tk.Specs) != 2 {
		t.Fatalf("setup: %+v", tk)
	}
	pr2RemoveProposals(a, "K-r20", "K-r21", "K-r22", "K-r23", "K-r24")
	res, back := act(t, a, confirm, reviewBatchBack, nil, "en")
	if back.Sub != "0" || len(pr2ChoiceValues(res.View)) != 20 || !pr2ViewHasText(res.View, "list changed") {
		t.Fatalf("clamped picker: %+v", back)
	}
	_, next := act(t, a, back, reviewBatchReview, map[string]string{reviewIDsField: "[]"}, "en")
	tk := a.getReviewTicketCopy(next.TID)
	if tk == nil || len(tk.Specs) != 1 || tk.Specs[0].ID != "K-r20" || tk.Specs[0].Fingerprint != "" {
		t.Fatalf("deselected item in ticket: %+v", tk)
	}
}

func TestPR2R3LaterBeforeConfirm(t *testing.T) {
	a, s := pr2Picker(t, 25)
	_, second := act(t, a, s, "review:batch:next", pr2Checks("K-r00"), "en")
	if _, err := a.c.Decide(t.Context(), "K-r00", "later", ""); err != nil {
		t.Fatal(err)
	}
	res, cs := act(t, a, second, reviewBatchReview, pr2Checks("K-r20"), "en")
	tk := a.getReviewTicketCopy(cs.TID)
	if tk == nil || !tk.Drift || len(tk.Specs) != 2 || tk.Specs[0].Fingerprint != "" || !strings.Contains(string(mustJSON(res.View)), "1 can be confirm") {
		t.Fatalf("later item executable: %+v", tk)
	}
	result, _ := act(t, a, cs, reviewBatchApply, nil, "en")
	if !strings.Contains(result.Toast, "Applied 1; skipped 1") || a.c.St.S.Proposal("K-r00").Status != "later" || a.c.St.S.Proposal("K-r20").Status != "accepted" {
		t.Fatal(result.Toast)
	}
}

func TestPR2R3EqualSizeDrift(t *testing.T) {
	for _, mode := range []string{"replace", "reorder"} {
		t.Run(mode, func(t *testing.T) {
			a, s := pr2Picker(t, 3)
			ps := a.c.St.S.Proposals
			if mode == "replace" {
				ps[2] = pr2UpdateProposal("K-new", "new")
			} else {
				ps[1], ps[2] = ps[2], ps[1]
			}
			if mode == "reorder" {
				v, _ := render(t, a, s, "en")
				if !pr2ViewHasText(v, "list changed") {
					t.Fatal("picker missed reorder")
				}
			}
			res, cs := act(t, a, s, reviewBatchReview, pr2Checks("K-r00"), "en")
			if tk := a.getReviewTicketCopy(cs.TID); tk == nil || !tk.Drift || !pr2ViewHasText(res.View, "queue changed") {
				t.Fatalf("confirmation missed drift: %+v", tk)
			}
		})
	}
}

func TestPR2R3EmptySourceOffset(t *testing.T) {
	for _, path := range []string{"cancel", "apply"} {
		t.Run(path, func(t *testing.T) {
			a, s := pr2Picker(t, 25)
			if s.BaseSub != "0" || a.getReviewBatchCopy(s.BID).SourceSub != "0" {
				t.Errorf("empty source offset: %+v", s)
			}
			_, s = act(t, a, s, "review:batch:next", pr2Checks("K-r00"), "en")
			if s.Sub != "20" {
				t.Fatal(s.Sub)
			}
			_, s = act(t, a, s, reviewBatchReview, pr2Checks("K-r20"), "en")
			if s.BaseSub != "0" {
				t.Errorf("overwritten source: %+v", s)
			}
			if path == "cancel" {
				_, s = act(t, a, s, reviewBatchBack, nil, "en")
				if s.Sub != "20" {
					t.Fatal(s.Sub)
				}
				_, s = act(t, a, s, reviewBatchCancel, nil, "en")
			} else {
				_, s = act(t, a, s, reviewBatchApply, nil, "en")
			}
			if s.Show != reviewGroupNormal || s.Sub != "0" || s.Batch != "" {
				t.Fatalf("return: %+v", s)
			}
		})
	}
}

func TestPR2R3PublishedBatchFeedback(t *testing.T) {
	for _, op := range []string{reviewBatchReview, reviewBatchRejectOp} {
		t.Run(op, func(t *testing.T) {
			a, s := pr2Picker(t, 2)
			_, cs := act(t, a, s, op, pr2Checks("K-r00", "K-r01"), "en")
			a.c.St.Lock()
			a.c.Publish()
			a.c.St.Unlock()
			if a.c.Live.Snapshot().State.Proposal("K-r00").Shown == "" {
				t.Fatal("first proposal not shown")
			}
			res, next := act(t, a, cs, reviewBatchApply, nil, "en")
			fb := a.getReviewFeedback(next.FB)
			if fb == nil || fb.Applied != 2 || fb.Blocked != 0 || !strings.Contains(res.Toast, "2; skipped 0; blocked 0; failed 0") || !pr2ViewHasText(res.View, "2 applied, 0 skipped, 0 blocked, 0 failed") {
				t.Fatalf("feedback=%+v toast=%s", fb, res.Toast)
			}
		})
	}
}

func TestPR2R3ConcreteChanges(t *testing.T) {
	en := trOf("en", "")
	n, lock := 5, false
	for _, tc := range []struct {
		kind   string
		change curate.Change
		batch  bool
		want   []string
	}{
		{"remove_alias", curate.Change{Update: &wire.KBUpdateParams{RemoveAliases: []string{"old-a", strings.Repeat("长", wire.StringMost), "old-b"}}}, false, []string{"old-a", "old-b"}},
		{"graph_merge", curate.Change{From: "node-source", Into: "node-target"}, false, []string{"node-source", "node-target"}},
		{"pin_fact", curate.Change{PinLine: "actual fact"}, true, []string{"actual fact"}},
		{"pin_practice", curate.Change{PinLine: "actual practice"}, true, []string{"actual practice"}},
		{"pin_knowledge", curate.Change{PinLine: "actual knowledge"}, true, []string{"actual knowledge"}},
		{"mail_downgrade", curate.Change{Update: &wire.KBUpdateParams{Kind: "chats", ID: "mail-1", Relevance: &n, Lock: &lock}}, true, []string{"5", "false"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			raw, _ := json.Marshal(tc.change)
			p := &store.Proposal{ID: "K-change", Status: "pending", Kind: tc.kind, Title: "suggestion", Detail: "generic detail", Target: "target", Change: raw}
			if batchCandidate(p) != tc.batch {
				t.Errorf("unexpected batch eligibility")
			}
			labels := []string{proposalChangeSummary(en, p)}
			if tc.batch {
				labels = append(labels, batchChoiceLabel(en, p), batchConfirmSub(en, p))
			} else {
				a := v4App(t)
				a.c.St.S.Proposals = []*store.Proposal{p}
				_, detail := render(t, a, page{Tab: tabReview, Open: p.ID}, "en")
				labels = append(labels, detail)
			}
			for _, label := range labels {
				for _, want := range tc.want {
					if !strings.Contains(label, want) {
						t.Errorf("missing %q in %s", want, label)
					}
				}
			}
		})
	}
}
