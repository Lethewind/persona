package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// batchTestProposal builds a pending mail-downgrade proposal against the sample
// fixture's project entity, with a stable Key that does not move on edit.
func batchTestProposal(t *testing.T, c *Curator, id string) *store.Proposal {
	t.Helper()
	n := 5
	change, _ := json.Marshal(Change{Update: &wire.KBUpdateParams{Kind: "projects", ID: "atlas", Relevance: &n}})
	p := &store.Proposal{ID: id, Kind: "mail_downgrade", Risk: "low", Title: "Update atlas",
		Target: "projects/atlas", Change: change, Key: "key-" + id, Status: "pending"}
	c.St.Lock()
	c.St.S.NextProp = 1
	c.St.S.Proposals = append(c.St.S.Proposals, p)
	c.St.Unlock()
	return p
}

// Editing Change after creation keeps Key but moves the SHA-256 fingerprint, so
// the batch snapshot detects the edit even though the legacy Key check missed it.
func TestDecideBatchFingerprintDetectsChangeDespiteSameKey(t *testing.T) {
	c, _ := newCurator(t, nil, "active")
	p := batchTestProposal(t, c, "K-fp1")
	before := ProposalFingerprint(p)

	var ch Change
	if err := json.Unmarshal(p.Change, &ch); err != nil {
		t.Fatal(err)
	}
	n := 9
	ch.Update.Relevance = &n
	edited, _ := json.Marshal(ch)
	c.St.Lock()
	p.Change = edited // Key intentionally left unchanged, as in a real edit
	c.St.Unlock()

	if p.Key != "key-K-fp1" {
		t.Fatalf("test setup changed Key: %q", p.Key)
	}
	if ProposalFingerprint(p) == before {
		t.Fatal("fingerprint must change when Change changes")
	}

	res := c.DecideBatch(context.Background(), "reject", []BatchSpec{{ID: p.ID, Fingerprint: before}})
	if len(res) != 1 || res[0].Outcome != BatchChanged {
		t.Fatalf("results = %+v, want changed", res)
	}
	if got := c.St.S.Proposal(p.ID).Status; got != "pending" {
		t.Fatalf("changed proposal must stay pending, got %s", got)
	}
}

// A concurrent decision that wins first must never be overwritten by a batch
// reject: the fingerprint covers the status and the check+decide are one lock.
func TestDecideBatchRejectNeverOverwritesEarlierAccept(t *testing.T) {
	c, _ := newCurator(t, nil, "active")
	p := batchTestProposal(t, c, "K-race1")
	fp := ProposalFingerprint(p)

	// Another path accepts first (the TOCTOU winner).
	if _, err := c.Decide(context.Background(), p.ID, "accept", ""); err != nil {
		t.Fatal(err)
	}
	res := c.DecideBatch(context.Background(), "reject", []BatchSpec{{ID: p.ID, Fingerprint: fp}})
	if len(res) != 1 {
		t.Fatalf("results = %+v", res)
	}
	// The old fingerprint no longer matches (status moved pending->accepted), so
	// the batch must report changed/decided and leave accepted untouched.
	if res[0].Outcome != BatchChanged && res[0].Outcome != BatchDecided {
		t.Fatalf("outcome = %s, want changed/decided", res[0].Outcome)
	}
	if got := c.St.S.Proposal(p.ID).Status; got != "accepted" {
		t.Fatalf("batch reject overwrote the earlier accept: status=%s", got)
	}
}

type conflictBatchSource struct {
	kbsrc.Source
}

func (s *conflictBatchSource) Update(_ context.Context, _ wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, &kbsrc.Conflict{Holders: map[string]string{"relevance": "user"}}
}

// A write conflict moves the proposal to held; DecideBatch reports blocked (not
// applied) even though Decide returns the conflict as an error.
func TestDecideBatchClassifiesHeldConflictAsBlocked(t *testing.T) {
	c, fx := newCurator(t, nil, "active")
	c.Src = &conflictBatchSource{Source: fx}
	p := batchTestProposal(t, c, "K-held1")
	fp := ProposalFingerprint(p)

	res := c.DecideBatch(context.Background(), "accept", []BatchSpec{{ID: p.ID, Fingerprint: fp}})
	if len(res) != 1 {
		t.Fatalf("results = %+v", res)
	}
	if res[0].Outcome != BatchBlocked {
		t.Fatalf("outcome = %s, want blocked: %+v", res[0].Outcome, res[0])
	}
	if p.Status != "held" || p.Needs == "" {
		t.Fatalf("proposal = status %s needs %q, want held with reason", p.Status, p.Needs)
	}
}

// Shadow proposals require an individual verdict, even with a matching fingerprint.
func TestDecideBatchShadowKBNotCountedApplied(t *testing.T) {
	c, _ := newCurator(t, nil, "active")
	p := batchTestProposal(t, c, "K-shadow1")
	c.St.Lock()
	p.Shadow = true
	c.St.Unlock()
	fp := ProposalFingerprint(p)

	res := c.DecideBatch(context.Background(), "accept", []BatchSpec{{ID: p.ID, Fingerprint: fp}})
	if len(res) != 1 || res[0].Outcome != BatchBlocked {
		t.Fatalf("results = %+v, want blocked", res)
	}
	if got := c.St.S.Proposal(p.ID).Status; got != "pending" {
		t.Fatalf("shadow proposal must stay pending, got %s", got)
	}
	if got := c.St.S.Proposal(p.ID).Verdict; got != "" {
		t.Fatalf("batch must not record an individual verdict, got %q", got)
	}
}

// Gone ids are reported separately and never fail the whole batch.
func TestDecideBatchGoneIsIsolated(t *testing.T) {
	c, _ := newCurator(t, nil, "active")
	p := batchTestProposal(t, c, "K-gone1")
	fp := ProposalFingerprint(p)
	c.St.Lock()
	c.St.S.Proposals = nil
	c.St.Unlock()

	res := c.DecideBatch(context.Background(), "reject", []BatchSpec{
		{ID: p.ID, Fingerprint: fp},
		{ID: "K-missing", Fingerprint: "x"},
	})
	if len(res) != 2 {
		t.Fatalf("results = %+v", res)
	}
	for _, r := range res {
		if r.Outcome != BatchGone {
			t.Errorf("%s outcome = %s, want gone", r.ID, r.Outcome)
		}
	}
}

// A spec without a fingerprint must never execute an existing proposal: the
// confirmation snapshot is incomplete and the user must select again.
func TestDecideBatchMissingFingerprintRejected(t *testing.T) {
	c, _ := newCurator(t, nil, "active")
	p := batchTestProposal(t, c, "K-nofp")
	res := c.DecideBatch(context.Background(), "accept", []BatchSpec{{ID: p.ID}})
	if len(res) != 1 || res[0].Outcome != BatchChanged {
		t.Fatalf("results = %+v, want changed/rejected", res)
	}
	if c.St.S.Proposal(p.ID).Status != "pending" {
		t.Fatalf("missing fingerprint must not decide the proposal, got %s", c.St.S.Proposal(p.ID).Status)
	}
}

// Concurrent Decide and DecideBatch on the same ids must stay race-free and the
// final state must be a single terminal decision, never a rejected overwrite of an
// accepted write (the fingerprint lock prevents it).
func TestDecideBatchConcurrentNoOverwrite(t *testing.T) {
	c, _ := newCurator(t, nil, "active")
	ids := make([]string, 12)
	specs := make([]BatchSpec, 0, 12)
	for i := range ids {
		id := fmt.Sprintf("K-conc-%02d", i)
		p := batchTestProposal(t, c, id)
		ids[i] = id
		specs = append(specs, BatchSpec{ID: id, Fingerprint: ProposalFingerprint(p)})
	}
	results := make(chan []BatchItemResult, 1)
	go func() {
		results <- c.DecideBatch(t.Context(), "accept", specs)
	}()
	rejected := make(map[string]bool)
	for _, id := range ids {
		_, err := c.Decide(t.Context(), id, "reject", "")
		rejected[id] = err == nil
	}
	got := <-results
	if len(got) != len(ids) {
		t.Fatalf("got %d results for %d proposals", len(got), len(ids))
	}
	for i, r := range got {
		p := c.St.S.Proposal(ids[i])
		if r.ID != p.ID {
			t.Fatalf("result %d = %s, want %s", i, r.ID, p.ID)
		}
		if rejected[p.ID] {
			if p.Status != "rejected" || p.ApplyLog != "" || (r.Outcome != BatchChanged && r.Outcome != BatchDecided) {
				t.Errorf("single reject won but status=%s log=%q result=%+v", p.Status, p.ApplyLog, r)
			}
		} else if r.Outcome != BatchApplied || p.Status != "accepted" || p.ApplyLog == "" {
			t.Errorf("batch accept won but status=%s log=%q result=%+v", p.Status, p.ApplyLog, r)
		}
	}
}

func TestDecideBatchAcceptRejectsStaleDetail(t *testing.T) {
	c, _ := newCurator(t, nil, "active")
	p := batchTestProposal(t, c, "K-stale")
	r := c.DecideBatch(t.Context(), "accept", []BatchSpec{{ID: p.ID, Fingerprint: ProposalFingerprint(p)}})
	if r[0].Outcome != BatchApplied || p.ApplyLog == "" {
		t.Fatalf("accept failed: %+v", r)
	}
	before := *p
	for _, action := range []string{"reject", "later", "accept", "edit", "keep:item", "right", "wrong"} {
		if _, err := c.Decide(t.Context(), p.ID, action, "different"); err == nil || !strings.Contains(err.Error(), "accepted") {
			t.Errorf("stale %s error = %v", action, err)
		}
		if !reflect.DeepEqual(before, *c.St.S.Proposal(p.ID)) {
			t.Fatalf("%s changed an accepted proposal", action)
		}
	}
}

func TestDecideBatchRequiresNormalPending(t *testing.T) {
	c, _ := newCurator(t, nil, "active")
	for _, status := range []string{"later", "auto", "rejected", "held", "blocked"} {
		p := batchTestProposal(t, c, "K-"+status)
		p.Status = status
		r := c.DecideBatch(t.Context(), "reject", []BatchSpec{{ID: p.ID, Fingerprint: ProposalFingerprint(p)}})
		if r[0].Outcome == BatchApplied || p.Status != status {
			t.Fatalf("%s: %+v", status, r)
		}
		_, err := c.Decide(t.Context(), p.ID, "reject", "")
		if status == "later" {
			if err != nil || p.Status != "rejected" {
				t.Fatalf("cannot resume later: %v", err)
			}
		} else if err == nil || p.Status != status {
			t.Errorf("terminal %s overwritten", status)
		}
	}
	for _, kind := range []string{"remove_alias", "graph_merge", "portrait_fact", "mail_downgrade"} {
		p := batchTestProposal(t, c, "K-"+kind)
		p.Kind = kind
		if kind == "mail_downgrade" {
			p.Risk = "high"
		}
		r := c.DecideBatch(t.Context(), "reject", []BatchSpec{{ID: p.ID, Fingerprint: ProposalFingerprint(p)}})
		if r[0].Outcome == BatchApplied || p.Status != "pending" {
			t.Fatalf("%s: %+v", kind, r)
		}
	}
}

func TestDecideBatchAfterPublish(t *testing.T) {
	for _, action := range []string{"accept", "reject"} {
		t.Run(action, func(t *testing.T) {
			c, _ := newCurator(t, nil, "active")
			c.Live = &Live{}
			var specs []BatchSpec
			for _, id := range []string{"K-first", "K-second"} {
				p := batchTestProposal(t, c, id)
				p.Shown = c.today()
				specs = append(specs, BatchSpec{ID: id, Fingerprint: ProposalFingerprint(p)})
			}
			c.St.Lock()
			c.Publish()
			c.St.Unlock()
			old := c.Live.Snapshot().State
			results := c.DecideBatch(t.Context(), action, specs)
			if len(results) != len(specs) {
				t.Fatal(results)
			}
			for _, r := range results {
				if r.Outcome != BatchApplied || c.St.S.Proposal(r.ID).Status != action+"ed" || old.Proposal(r.ID).Status != "pending" {
					t.Errorf("wrong outcome after Publish: %+v", r)
				}
			}
		})
	}
}

func TestDecideBatchPendingWALBlocksConflictingDecision(t *testing.T) {
	ctx := context.Background()
	c, fx := newCurator(t, nil, "review")
	p := batchPin(c, "atlas", "first")
	spec := BatchSpec{ID: p.ID, Fingerprint: ProposalFingerprint(p)}
	c.Src = &failUpdateSource{Source: fx, id: "atlas", err: fmt.Errorf("update unavailable")}
	if got := c.DecideBatch(ctx, "accept", []BatchSpec{spec}); len(got) != 1 || got[0].Outcome != BatchFailed {
		t.Fatalf("first accept = %+v", got)
	}
	c.Src = fx
	if got := c.DecideBatch(ctx, "reject", []BatchSpec{spec}); len(got) != 1 || got[0].Outcome != BatchBlocked || got[0].Message == "" {
		t.Errorf("reject = %+v, want blocked with reason", got)
	}
	for _, action := range []string{"later", "edit", "reject"} {
		if msg, err := c.Decide(ctx, p.ID, action, "changed"); err == nil || msg != "" {
			t.Errorf("%s with pending write = %q, %v", action, msg, err)
		}
	}
	if ProposalFingerprint(c.St.S.Proposal(p.ID)) != spec.Fingerprint || len(fx.Writes()) != 0 {
		t.Error("conflicting decision changed the proposal or the knowledge base")
	}

	// Older versions could already have saved a rejection alongside the failed accept.
	c.St.S.Proposal(p.ID).Status = "rejected"
	if err := c.St.Save(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(c.St.Dir)
	if err != nil {
		t.Fatal(err)
	}
	c.St = reopened
	if err := c.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if got := c.St.S.Proposal(p.ID).Status; got != "rejected" || len(fx.Writes()) != 0 || len(c.St.S.Applied) != 0 {
		t.Errorf("recovered status = %s, writes = %d, applied = %d", got, len(fx.Writes()), len(c.St.S.Applied))
	}
	if w, err := c.St.ReadProposalWAL(p.ID); err != nil || w == nil {
		t.Fatalf("unresolved write lost: %v, %v", w, err)
	}
}

func batchPin(c *Curator, id, line string) *store.Proposal {
	return c.propose("pin_fact", line, "", "projects/"+id, Change{
		Update: &wire.KBUpdateParams{Kind: "projects", ID: id}, PinLine: line,
	}, nil, nil, "")
}

type failFirstBatchUpdate struct {
	kbsrc.Source
	failed bool
}

func (s *failFirstBatchUpdate) Update(ctx context.Context, up wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	if !s.failed {
		s.failed = true
		return nil, fmt.Errorf("update unavailable")
	}
	return s.Source.Update(ctx, up)
}

func TestDecideBatchPendingWALBlocksOnlySameField(t *testing.T) {
	ctx := context.Background()
	c, fx := newCurator(t, nil, "review")
	first := batchPin(c, "atlas", "first")
	second := batchPin(c, "atlas", "second")
	other := batchPin(c, "old", "independent")
	n := 5
	mail := c.propose("mail_downgrade", "mail", "", "projects/atlas", Change{
		Update: &wire.KBUpdateParams{Kind: "projects", ID: "atlas", Relevance: &n},
	}, nil, nil, "")
	var specs []BatchSpec
	for _, p := range []*store.Proposal{first, second, other, mail} {
		specs = append(specs, BatchSpec{ID: p.ID, Fingerprint: ProposalFingerprint(p)})
	}
	c.Src = &failFirstBatchUpdate{Source: fx}
	got := c.DecideBatch(ctx, "accept", specs)
	if len(got) != 4 || got[0].Outcome != BatchFailed || got[1].Outcome != BatchBlocked ||
		got[2].Outcome != BatchApplied || got[3].Outcome != BatchApplied {
		t.Errorf("batch outcomes = %+v", got)
	}
	if ws, err := c.St.PendingProposalWALs(); err != nil || len(ws) != 1 || ws[0].Proposal != first.ID {
		t.Fatalf("want only the first WAL, got %+v, %v", ws, err)
	}
	reopened, err := store.Open(c.St.Dir)
	if err != nil {
		t.Fatal(err)
	}
	c.St, c.Src = reopened, fx
	if err := c.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"accepted", "pending", "accepted", "accepted"} {
		if p := c.St.S.Proposal(specs[i].ID); p == nil || p.Status != want {
			t.Errorf("proposal %s after recovery = %+v, want %s", specs[i].ID, p, want)
		}
	}
	if len(c.St.S.Applied) != 3 || len(fx.Writes()) != 3 {
		t.Errorf("applied = %d, writes = %d", len(c.St.S.Applied), len(fx.Writes()))
	}
	if ws, err := c.St.PendingProposalWALs(); err != nil || len(ws) != 0 {
		t.Fatalf("after recovery: %+v, %v", ws, err)
	}
	for id, want := range map[string]string{"atlas": "first", "old": "independent"} {
		d, err := fx.Get(ctx, "projects", id)
		if err != nil || kbsrc.DecodeMeta(d).Pinned != want {
			t.Fatalf("pin on %s = %q, %v", id, kbsrc.DecodeMeta(d).Pinned, err)
		}
	}
	if _, err := c.Decide(ctx, second.ID, "accept", ""); err != nil {
		t.Fatal(err)
	}
	if d, err := fx.Get(ctx, "projects", "atlas"); err != nil || kbsrc.DecodeMeta(d).Pinned != "first\nsecond" {
		t.Fatalf("retry pin = %q, %v", kbsrc.DecodeMeta(d).Pinned, err)
	}
}

func TestProposalWALEditRestart(t *testing.T) {
	for _, mode := range []string{"recover", "retry", "later edit"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			c, fx := newCurator(t, nil, "review")
			p := batchPin(c, "atlas", "original")
			if err := c.St.Save(); err != nil {
				t.Fatal(err)
			}
			c.Src = &crashAfterUpdateSource{Source: fx, crashOn: 1}
			if _, err := c.Decide(ctx, p.ID, "edit", "edited"); !errors.Is(err, errCrashAfterUpdate) {
				t.Fatalf("edit did not reach the source: %v", err)
			}
			if mode == "later edit" {
				var ch Change
				if err := json.Unmarshal(p.Change, &ch); err != nil {
					t.Fatal(err)
				}
				ch.PinLine = "newer"
				p.Change, _ = json.Marshal(ch)
				if err := c.St.Save(); err != nil {
					t.Fatal(err)
				}
			}
			st, err := store.Open(c.St.Dir)
			if err != nil {
				t.Fatal(err)
			}
			c.St, c.Src = st, fx
			if mode == "retry" {
				if _, err := c.Decide(ctx, p.ID, "accept", ""); err != nil {
					t.Fatal(err)
				}
			} else if err := c.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			got := st.S.Proposal(p.ID)
			var ch Change
			if err := json.Unmarshal(got.Change, &ch); err != nil {
				t.Fatal(err)
			}
			w, err := st.ReadProposalWAL(p.ID)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "later edit" {
				if got.Status != "pending" || ch.PinLine != "newer" || w == nil || len(fx.Writes()) != 1 || len(st.S.Applied) != 0 {
					t.Fatal("recovery overwrote a later edit or discarded its conflicting record")
				}
				return
			}
			if got.Status != "accepted" || ch.PinLine != "edited" || w != nil || len(st.S.Applied) != 1 {
				t.Fatalf("status=%s pin=%q pending=%t applied=%d", got.Status, ch.PinLine, w != nil, len(st.S.Applied))
			}
			if d, err := fx.Get(ctx, "projects", "atlas"); err != nil || kbsrc.DecodeMeta(d).Pinned != "edited" {
				t.Fatalf("replayed pin = %q, %v", kbsrc.DecodeMeta(d).Pinned, err)
			}
		})
	}
}

func TestProposalWALOverlappingRecovery(t *testing.T) {
	ctx := t.Context()
	c, fx := newCurator(t, nil, "review")
	first := batchPin(c, "atlas", "first")
	second := batchPin(c, "atlas", "second")
	other := batchPin(c, "old", "independent")
	mail := batchTestProposal(t, c, "K-mail")
	if err := c.St.Save(); err != nil {
		t.Fatal(err)
	}
	// Legacy writers could prepare two full replacements before either update reached the source.
	for _, p := range []*store.Proposal{first, second, other, mail} {
		var ch Change
		if err := json.Unmarshal(p.Change, &ch); err != nil {
			t.Fatal(err)
		}
		if _, err := c.prepareWrite(ctx, p, ch, false, "manual", true); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(c.St.Dir)
	if err != nil {
		t.Fatal(err)
	}
	c.St = st
	for range 2 {
		if err := c.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		for _, p := range []*store.Proposal{first, second} {
			if w, err := st.ReadProposalWAL(p.ID); err != nil || w == nil || st.S.Proposal(p.ID).Status != "pending" {
				t.Fatalf("conflicting proposal %s was replayed or lost: %v", p.ID, err)
			}
		}
		if len(fx.Writes()) != 2 || len(st.S.Applied) != 2 || st.S.Proposal(other.ID).Status != "accepted" || st.S.Proposal(mail.ID).Status != "accepted" {
			t.Fatal("only the independent entity and field should complete")
		}
	}
}

func TestProposalWALUndo(t *testing.T) {
	ctx := t.Context()
	c, fx := newCurator(t, nil, "review")
	first := batchPin(c, "atlas", "first")
	second := batchPin(c, "atlas", "second")
	mail := batchTestProposal(t, c, "K-mail")
	for _, p := range []*store.Proposal{first, mail} {
		if _, err := c.Decide(ctx, p.ID, "accept", ""); err != nil {
			t.Fatal(err)
		}
	}
	c.Src = &failFirstBatchUpdate{Source: fx}
	if _, err := c.Decide(ctx, second.ID, "accept", ""); err == nil {
		t.Fatal("expected the second pin to fail")
	}
	c.Src = fx
	if err := c.Undo(ctx, first.ApplyLog); !errors.Is(err, errPendingWrite) || !strings.Contains(err.Error(), second.ID) {
		t.Fatalf("undo should identify the pending pin: %v", err)
	}
	n, skipped, err := c.UndoRun(ctx, "manual")
	if err != nil || n != 1 || len(skipped) != 1 || !strings.Contains(skipped[0], second.ID) || mail.Status != "undone" || first.Status != "accepted" {
		t.Fatalf("undo run = %d, %v, %v", n, skipped, err)
	}
	if err := c.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if d, err := fx.Get(ctx, "projects", "atlas"); err != nil || kbsrc.DecodeMeta(d).Pinned != "first\nsecond" {
		t.Fatalf("recovered pins = %q, %v", kbsrc.DecodeMeta(d).Pinned, err)
	}
	for _, p := range []*store.Proposal{second, first} {
		if err := c.Undo(ctx, p.ApplyLog); err != nil {
			t.Fatalf("undo after recovery: %v", err)
		}
	}
}
