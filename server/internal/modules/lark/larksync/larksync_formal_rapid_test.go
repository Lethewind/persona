package larksync

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/extensions/lark/syncread"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
	"github.com/nwverse/persona/server/extensions/lark/syncrun"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// rapidHits records which property branches a Rapid run actually explored.
// RequireHits fails closed when a generator collapses and stops reaching one.
type rapidHits struct{ seen map[string]int }

func newRapidHits() *rapidHits { return &rapidHits{seen: map[string]int{}} }

func (h *rapidHits) hit(key string) { h.seen[key]++ }

func (h *rapidHits) require(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if h.seen[key] == 0 {
			t.Fatalf("RequireHits: branch %q was never hit", key)
		}
	}
}

// TestRapidLarkSyncTenureSwitch checks writer tenure switching, refusal
// rollback and late-commit fencing through real HandOver/TakeBack calls.
func TestRapidLarkSyncTenureSwitch(t *testing.T) {
	outerT := t
	hits := newRapidHits()
	rapid.Check(t, func(t *rapid.T) {
		repeats := 1
		if testing.Short() {
			repeats = 5
		}
		for i := 0; i < repeats; i++ {
			op := rapid.SampledFrom([]string{
				"refuse_member", "refuse_other_app", "refuse_unmigrated",
				"refuse_running", "handover_then_late", "handover_then_takeback",
			}).Draw(t, "op")
			h := newHub(outerT, syncreadtest.NewClock(), "https://open.feishu.cn", true)
			ctx := context.Background()
			key := h.key
			switch op {
			case "refuse_member":
				h.host.member.Store(true)
				if err := h.svc.HandOver(ctx); !errors.Is(err, errNoSuccessor) {
					t.Fatalf("member HandOver = %v, want errNoSuccessor", err)
				}
				if h.owner() != capabilitywire.OwnerBuiltin {
					t.Fatalf("member refusal changed owner to %s", h.owner())
				}
				hits.hit(op)
			case "refuse_other_app":
				h.addSyncBot(outerT, "bsync", "cli_sync", larksyncwire.TierDocs)
				h.adopt(outerT, "bsync", "ou_other", "tok", "ref", time.Hour)
				if err := h.svc.HandOver(ctx); !errors.Is(err, errOtherApp) {
					t.Fatalf("other app HandOver = %v, want errOtherApp", err)
				}
				if h.owner() != capabilitywire.OwnerBuiltin {
					t.Fatalf("other app refusal changed owner to %s", h.owner())
				}
				hits.hit(op)
			case "refuse_unmigrated":
				h.host.primaryApp.Tokens = nil
				h.host.primaryApp.AppSecret = "secret"
				if err := h.svc.HandOver(ctx); !errors.Is(err, errNoSuccessor) {
					t.Fatalf("unmigrated HandOver = %v, want errNoSuccessor", err)
				}
				if h.owner() != capabilitywire.OwnerBuiltin {
					t.Fatalf("unmigrated refusal changed owner to %s", h.owner())
				}
				hits.hit(op)
			case "refuse_running":
				rt := h.svc.claimRun(key)
				if rt == nil {
					t.Fatal("claimRun refused")
				}
				err := h.svc.HandOver(ctx)
				h.svc.releaseRun(key, rt)
				if !errors.Is(err, errRunning) {
					t.Fatalf("running HandOver = %v, want errRunning", err)
				}
				if h.owner() != capabilitywire.OwnerBuiltin {
					t.Fatalf("running refusal changed owner to %s", h.owner())
				}
				hits.hit(op)
			case "handover_then_late":
				held, err := h.store.LarkSyncTenure(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if err := h.svc.HandOver(ctx); err != nil {
					t.Fatalf("HandOver = %v", err)
				}
				rs := runStore{store: h.store, key: key, commit: func(cctx context.Context, cursors map[string]string, recs []larksyncwire.IndexRecord, rows []larksyncwire.OutboxRow) error {
					return h.store.CommitLarkSyncRun(cctx, held, key, cursors, recs, rows)
				}}
				if err := rs.Commit(ctx, map[string]string{"drive": "late"}, nil, nil); !errors.Is(err, syncrun.ErrRefused) {
					t.Fatalf("late commit = %v, want ErrRefused", err)
				}
				if h.owner() != capabilitywire.OwnerExtension || h.ext.job == nil {
					t.Fatalf("late commit moved owner=%s job=%v", h.owner(), h.ext.job != nil)
				}
				hits.hit(op)
			case "handover_then_takeback":
				if err := h.svc.HandOver(ctx); err != nil {
					t.Fatalf("HandOver = %v", err)
				}
				if h.owner() != capabilitywire.OwnerExtension {
					t.Fatalf("HandOver owner = %s", h.owner())
				}
				if err := h.svc.TakeBack(ctx); err != nil {
					t.Fatalf("TakeBack = %v", err)
				}
				if h.owner() != capabilitywire.OwnerBuiltin {
					t.Fatalf("TakeBack owner = %s", h.owner())
				}
				if h.ext.job == nil {
					t.Fatal("token-only extension was not restarted")
				}
				if n := len(h.ext.storage.Colls["accounts"]); n != 0 {
					t.Fatalf("takeback left %d extension accounts", n)
				}
				hits.hit(op)
			}
		}
	})
	hits.require(t, "refuse_member", "refuse_other_app", "refuse_unmigrated",
		"refuse_running", "handover_then_late", "handover_then_takeback")
}

// TestRapidLarkSyncRuntimeFencing checks single-flight run claims, holdRuns,
// generation revocation, cursor cleanup and stale finish fencing.
func TestRapidLarkSyncRuntimeFencing(t *testing.T) {
	outerT := t
	hits := newRapidHits()
	rapid.Check(t, func(t *rapid.T) {
		repeats := 1
		if testing.Short() {
			repeats = 5
		}
		for i := 0; i < repeats; i++ {
			op := rapid.SampledFrom([]string{
				"claim_conflict", "held_blocks", "revoke_mid_run",
				"stale_finish", "forget_deletes_cursors", "removed_during_run",
			}).Draw(t, "op")
			w := newServiceWorld(outerT)
			ctx := context.Background()
			key, acc := w.adopt(outerT, larksyncwire.PrimaryBot, "ou_rt", "acc-rt", "ref-rt", 2*time.Hour)
			switch op {
			case "claim_conflict":
				first := w.svc.claimRun(key)
				if first == nil {
					t.Fatal("first claimRun refused")
				}
				if second := w.svc.claimRun(key); second != nil {
					t.Fatal("second claimRun overlapped the active run")
				}
				w.svc.releaseRun(key, first)
				hits.hit(op)
			case "held_blocks":
				release, err := w.svc.holdRuns()
				if err != nil {
					t.Fatalf("holdRuns = %v", err)
				}
				if rt := w.svc.claimRun(key); rt != nil {
					t.Fatal("claimRun succeeded while held")
				}
				release()
				rt := w.svc.claimRun(key)
				if rt == nil {
					t.Fatal("claimRun failed after release")
				}
				w.svc.releaseRun(key, rt)
				hits.hit(op)
			case "revoke_mid_run":
				w.script(larksyncwire.PrimaryBot, acc, func(context.Context, syncread.Binding, func(context.Context) (string, error), map[string]string, syncread.Index) (syncread.Result, error) {
					w.svc.runtime(key).markRevoked()
					return syncread.Result{Cursors: map[string]string{"drive": "stale"}}, nil
				})
				if err := w.svc.runSync(ctx, key); !errors.Is(err, errNoBinding) {
					t.Fatalf("revoked run = %v, want errNoBinding", err)
				}
				if got := w.store.cursorsOf(key); len(got) != 0 {
					t.Fatalf("revoked run wrote cursors %v", got)
				}
				hits.hit(op)
			case "stale_finish":
				oldAuth := w.binding(outerT, key).AuthorizedAt
				rt := w.svc.claimRun(key)
				if rt == nil {
					t.Fatal("claimRun refused")
				}
				w.advance(time.Hour)
				if _, err := w.svc.change(ctx, func(st *syncState) error {
					st.binding(key).AuthorizedAt = w.now()
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if gone := w.svc.finishRun(ctx, key, larksyncwire.ModeFull, syncrun.Outcome{}, oldAuth); gone {
					t.Fatal("stale finishRun reported gone")
				}
				w.svc.releaseRun(key, rt)
				if b := w.binding(outerT, key); b.Health != larksyncwire.HealthOK {
					t.Fatalf("stale finish overwrote health to %q", b.Health)
				}
				hits.hit(op)
			case "forget_deletes_cursors":
				held, err := w.store.LarkSyncTenure(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if err := w.store.CommitLarkSyncRun(ctx, held, key, map[string]string{"drive": "1"}, nil, nil); err != nil {
					t.Fatal(err)
				}
				rt := w.svc.runtime(key)
				rt.markRevoked()
				w.svc.forget(ctx, key)
				if got := w.store.cursorsOf(key); len(got) != 0 {
					t.Fatalf("forget left cursors %v", got)
				}
				w.svc.rtMu.Lock()
				dropped := w.svc.runtimes[key] == nil
				w.svc.rtMu.Unlock()
				if !dropped {
					t.Fatal("idle revoked runtime was not dropped")
				}
				hits.hit(op)
			case "removed_during_run":
				w.script(larksyncwire.PrimaryBot, acc, func(ctx context.Context, _ syncread.Binding, _ func(context.Context) (string, error), _ map[string]string, _ syncread.Index) (syncread.Result, error) {
					_, err := w.svc.change(ctx, func(st *syncState) error {
						st.deleteBinding(key)
						return nil
					})
					if err != nil {
						return syncread.Result{}, err
					}
					return syncread.Result{Cursors: map[string]string{"drive": "gone"}}, nil
				})
				if err := w.svc.runSync(ctx, key); !errors.Is(err, errNoBinding) {
					t.Fatalf("removed-during-run = %v, want errNoBinding", err)
				}
				if got := w.store.cursorsOf(key); len(got) != 0 {
					t.Fatalf("removed-during-run left cursors %v", got)
				}
				hits.hit(op)
			}
		}
	})
	hits.require(t, "claim_conflict", "held_blocks", "revoke_mid_run",
		"stale_finish", "forget_deletes_cursors", "removed_during_run")
}

// TestRapidLarkSyncTokenRefresh checks single-flight refresh, unsaved rotated
// token durability, zero-expiry freshness, invalid_grant and reminders.
func TestRapidLarkSyncTokenRefresh(t *testing.T) {
	outerT := t
	hits := newRapidHits()
	rapid.Check(t, func(t *rapid.T) {
		repeats := 1
		if testing.Short() {
			repeats = 5
		}
		for i := 0; i < repeats; i++ {
			op := rapid.SampledFrom([]string{
				"single_flight", "unsaved_transient", "zero_expiry",
				"invalid_grant", "remind_expired", "remind_dedup",
			}).Draw(t, "op")
			w := newServiceWorld(outerT)
			ctx := context.Background()
			key, _ := w.adopt(outerT, larksyncwire.PrimaryBot, "ou_tk", "acc-old", "ref-old", 5*time.Minute)
			switch op {
			case "single_flight":
				tok1, err := w.svc.accessToken(ctx, key, "")
				if err != nil || tok1 != "acc-ref-old+" {
					t.Fatalf("first accessToken = %q, %v", tok1, err)
				}
				tok2, err := w.svc.accessToken(ctx, key, "")
				if err != nil || tok2 != tok1 {
					t.Fatalf("second accessToken = %q, %v", tok2, err)
				}
				if n := w.ua.refreshes.Load(); n != 1 {
					t.Fatalf("single-flight refreshes = %d, want 1", n)
				}
				if got, _ := w.svc.open(w.binding(outerT, key).RefreshTokenEnc); got != "ref-old+" {
					t.Fatalf("persisted refresh token = %q", got)
				}
				hits.hit(op)
			case "unsaved_transient":
				w.store.mu.Lock()
				w.store.failPutRemaining = 10
				w.store.mu.Unlock()
				var err error
				// In a bubble the waits between the tries of the save take no time.
				synctest.Test(outerT, func(*testing.T) { _, err = w.svc.accessToken(ctx, key, "") })
				if err == nil {
					t.Fatal("expected save failure")
				}
				rt := w.svc.runtime(key)
				if rt.unsaved == nil || rt.unsaved.RefreshToken != "ref-old+" {
					t.Fatalf("unsaved rotated token = %+v", rt.unsaved)
				}
				w.store.mu.Lock()
				w.store.failPutRemaining = 0
				w.store.mu.Unlock()
				tok, err := w.svc.accessToken(ctx, key, "")
				if err != nil || tok != "acc-ref-old+" {
					t.Fatalf("flush accessToken = %q, %v", tok, err)
				}
				if rt.unsaved != nil {
					t.Fatalf("unsaved token kept after flush: %+v", rt.unsaved)
				}
				if n := w.ua.refreshes.Load(); n != 1 {
					t.Fatalf("flush refreshed again: %d", n)
				}
				hits.hit(op)
			case "zero_expiry":
				if _, err := w.svc.change(ctx, func(st *syncState) error {
					st.binding(key).TokenExpiresAt = time.Time{}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				tok, err := w.svc.accessToken(ctx, key, "")
				if err != nil || tok != "acc-old" || w.ua.refreshes.Load() != 0 {
					t.Fatalf("zero expiry fresh = %q, %v refreshes=%d", tok, err, w.ua.refreshes.Load())
				}
				tok, err = w.svc.accessToken(ctx, key, "acc-old")
				if err != nil || tok != "acc-ref-old+" || w.ua.refreshes.Load() != 1 {
					t.Fatalf("zero expiry refused = %q, %v refreshes=%d", tok, err, w.ua.refreshes.Load())
				}
				hits.hit(op)
			case "invalid_grant":
				w.ua.refresh = func(larksyncwire.App, string) (larksyncwire.Token, error) {
					return larksyncwire.Token{}, &larksyncwire.Error{Kind: larksyncwire.ErrKindInvalidGrant, Op: "refresh", Code: 20064}
				}
				if _, err := w.svc.accessToken(ctx, key, ""); errorKindOf(err) != larksyncwire.ErrKindInvalidGrant {
					t.Fatalf("invalid grant = %v", err)
				}
				if b := w.binding(outerT, key); b.Health != larksyncwire.HealthNeedsReauth {
					t.Fatalf("health = %q, want needs_reauth", b.Health)
				}
				if _, err := w.svc.accessToken(ctx, key, ""); errorKindOf(err) != larksyncwire.ErrKindInvalidGrant {
					t.Fatalf("reauth call = %v", err)
				}
				if n := w.ua.refreshes.Load(); n != 1 {
					t.Fatalf("needs_reauth retried refresh: %d", n)
				}
				hits.hit(op)
			case "remind_expired":
				if _, err := w.svc.change(ctx, func(st *syncState) error {
					st.binding(key).AuthorizedAt = w.now().Add(-authLasts - time.Hour)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				w.svc.remind(ctx)
				if b := w.binding(outerT, key); b.Health != larksyncwire.HealthNeedsReauth {
					t.Fatalf("expired health = %q", b.Health)
				}
				if n := len(w.pushes()); n != 0 {
					t.Fatalf("expired pushes = %d", n)
				}
				hits.hit(op)
			case "remind_dedup":
				if _, err := w.svc.change(ctx, func(st *syncState) error {
					b := st.binding(key)
					b.AuthorizedAt = w.now().Add(-authLasts + 14*24*time.Hour - time.Hour)
					b.RemindedDays, b.RemindedFor = nil, time.Time{}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				w.svc.remind(ctx)
				w.svc.remind(ctx)
				if n := len(w.pushes()); n != 1 {
					t.Fatalf("dedup pushes = %d, want 1", n)
				}
				if days := w.binding(outerT, key).RemindedDays; len(days) != 1 || days[0] != 14 {
					t.Fatalf("reminded days = %v, want [14]", days)
				}
				hits.hit(op)
			}
		}
	})
	hits.require(t, "single_flight", "unsaved_transient", "zero_expiry",
		"invalid_grant", "remind_expired", "remind_dedup")
}

// TestRapidLarkSyncSchedulerHealth checks scheduler gates, KB kick gating,
// outbox pagination, status rollup, failed-step recovery and approvals.
func TestRapidLarkSyncSchedulerHealth(t *testing.T) {
	outerT := t
	hits := newRapidHits()
	rapid.Check(t, func(t *rapid.T) {
		repeats := 1
		if testing.Short() {
			repeats = 5
		}
		for i := 0; i < repeats; i++ {
			op := rapid.SampledFrom([]string{
				"tick_member", "clean_kick", "failed_nokick",
				"outbox_pages", "status_rollup",
			}).Draw(t, "op")
			w := newServiceWorld(outerT)
			ctx := context.Background()
			switch op {
			case "tick_member":
				w.host.member.Store(true)
				w.svc.tickOnce(ctx)
				if len(w.ran) != 0 {
					t.Fatalf("member hub ran %v", w.ran)
				}
				hits.hit(op)
			case "clean_kick":
				_, acc := w.adopt(outerT, larksyncwire.PrimaryBot, "ou_ck", "acc-ck", "ref-ck", 2*time.Hour)
				w.script(larksyncwire.PrimaryBot, acc, func(context.Context, syncread.Binding, func(context.Context) (string, error), map[string]string, syncread.Index) (syncread.Result, error) {
					return syncread.Result{Docs: []syncread.Doc{{Key: larksyncwire.KeyDoc + "d1", Kind: "docs", ObjToken: "d1", Title: "D", Revision: 1, Body: "# D"}}}, nil
				})
				w.svc.tickOnce(ctx)
				if len(w.kicks()) == 0 {
					t.Fatal("clean run did not kick")
				}
				hits.hit(op)
			case "failed_nokick":
				_, acc := w.adopt(outerT, larksyncwire.PrimaryBot, "ou_fk", "acc-fk", "ref-fk", 2*time.Hour)
				w.script(larksyncwire.PrimaryBot, acc, func(context.Context, syncread.Binding, func(context.Context) (string, error), map[string]string, syncread.Index) (syncread.Result, error) {
					return syncread.Result{}, &larksyncwire.Error{Kind: larksyncwire.ErrKindOther, Op: "read", Msg: "boom"}
				})
				w.svc.tickOnce(ctx)
				if len(w.kicks()) != 0 {
					t.Fatalf("failed run kicked %v", w.kicks())
				}
				hits.hit(op)
			case "outbox_pages":
				held, err := w.store.LarkSyncTenure(ctx)
				if err != nil {
					t.Fatal(err)
				}
				rows := []larksyncwire.OutboxRow{
					{Kind: larksyncwire.OutboxChat, CanonicalKey: "c1", Payload: larksyncwire.OutboxPayload(`{}`)},
					{Kind: larksyncwire.OutboxChat, CanonicalKey: "c2", Payload: larksyncwire.OutboxPayload(`{}`)},
				}
				if err := w.store.CommitLarkSyncRun(ctx, held, "b~k", nil, nil, rows); err != nil {
					t.Fatal(err)
				}
				conn := syncConnector{w.svc}
				batches, next, more, err := conn.Changes(ctx, "", 2)
				if err != nil || len(batches) != 2 || next != "2" || !more {
					t.Fatalf("page1 = %d %q %v %v", len(batches), next, more, err)
				}
				batches, next2, more2, err := conn.Changes(ctx, next, 2)
				if err != nil || len(batches) != 0 || next2 != next || more2 {
					t.Fatalf("page2 = %d %q %v %v", len(batches), next2, more2, err)
				}
				hits.hit(op)
			case "status_rollup":
				key, _ := w.adopt(outerT, larksyncwire.PrimaryBot, "ou_sr", "acc-sr", "ref-sr", 2*time.Hour)
				if st := (syncConnector{w.svc}).Status(ctx); st.State != connectorwire.StateOK {
					t.Fatalf("status = %q, want ok", st.State)
				}
				if _, err := w.svc.change(ctx, func(st *syncState) error {
					st.binding(key).Health = larksyncwire.HealthNeedsReauth
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if st := (syncConnector{w.svc}).Status(ctx); st.State != connectorwire.StateNotSignedIn {
					t.Fatalf("status after reauth = %q, want not_signed_in", st.State)
				}
				hits.hit(op)
			}
		}
	})
	hits.require(t, "tick_member", "clean_kick", "failed_nokick", "outbox_pages", "status_rollup")

	rapid.Check(t, func(t *rapid.T) {
		repeats := 1
		if testing.Short() {
			repeats = 5
		}
		for i := 0; i < repeats; i++ {
			op := rapid.SampledFrom([]string{
				"partial_recovery", "full_clean_clears", "overflow_unknown",
				"awaiting_untouched", "degraded_cleared",
			}).Draw(t, "op")
			w := newServiceWorld(outerT)
			ctx := context.Background()
			switch op {
			case "partial_recovery":
				key, _ := w.adopt(outerT, larksyncwire.PrimaryBot, "ou_pr", "acc-pr", "ref-pr", 2*time.Hour)
				now := w.now()
				if _, err := w.svc.change(ctx, func(st *syncState) error {
					b := st.binding(key)
					b.observe(false, true, runOutcome{at: now, code: connectorwire.SyncReadFailed, slot: now, failed: []string{"step1", "step2"}})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := w.svc.change(ctx, func(st *syncState) error {
					st.binding(key).observe(false, true, runOutcome{at: now.Add(time.Minute), code: connectorwire.SyncReadFailed, slot: now, partial: true, failed: []string{"step2"}, completed: []string{"step1"}})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if b := w.binding(outerT, key); len(b.FullFailed) != 1 || b.FullFailed[0] != "step2" {
					t.Fatalf("partial still fails: %v", b.FullFailed)
				}
				if _, err := w.svc.change(ctx, func(st *syncState) error {
					st.binding(key).observe(false, true, runOutcome{at: now.Add(2 * time.Minute), code: "", slot: now, partial: true, completed: []string{"step2"}})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if b := w.binding(outerT, key); b.FullSync.ActiveFailure() || len(b.FullFailed) != 0 {
					t.Fatalf("partial recovery left %v active=%v", b.FullFailed, b.FullSync.ActiveFailure())
				}
				hits.hit(op)
			case "full_clean_clears":
				key, _ := w.adopt(outerT, larksyncwire.PrimaryBot, "ou_fc", "acc-fc", "ref-fc", 2*time.Hour)
				now := w.now()
				if _, err := w.svc.change(ctx, func(st *syncState) error {
					b := st.binding(key)
					b.observe(false, true, runOutcome{at: now, code: connectorwire.SyncReadFailed, slot: now, failed: []string{"step1", "step2"}})
					b.observe(true, true, runOutcome{at: now, code: connectorwire.SyncReadFailed, slot: now, failed: []string{"step1"}})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := w.svc.change(ctx, func(st *syncState) error {
					st.binding(key).observe(false, true, runOutcome{at: now.Add(time.Minute), code: "", slot: now, completed: []string{"step1", "step2"}})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if b := w.binding(outerT, key); b.FullSync.ActiveFailure() || b.IncrementalSync.ActiveFailure() || len(b.FullFailed) != 0 || len(b.IncrementalFailed) != 0 {
					t.Fatalf("full clean left full=%v inc=%v", b.FullFailed, b.IncrementalFailed)
				}
				hits.hit(op)
			case "overflow_unknown":
				key, _ := w.adopt(outerT, larksyncwire.PrimaryBot, "ou_ov", "acc-ov", "ref-ov", 2*time.Hour)
				now := w.now()
				many := make([]string, 51)
				for i := range many {
					many[i] = "step" + string(rune('a'+i%26)) + string(rune('a'+i/26))
				}
				if _, err := w.svc.change(ctx, func(st *syncState) error {
					b := st.binding(key)
					b.observe(false, true, runOutcome{at: now, code: connectorwire.SyncReadFailed, slot: now, failed: []string{"first"}})
					b.observe(false, true, runOutcome{at: now.Add(time.Minute), code: connectorwire.SyncReadFailed, slot: now, failed: many})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if got := w.binding(outerT, key).FullFailed; len(got) != 1 || got[0] != stepUnknown {
					t.Fatalf("overflow failed steps = %v, want [%q]", got, stepUnknown)
				}
				hits.hit(op)
			case "awaiting_untouched":
				w.addSyncBot(outerT, "bsync", "cli_b", larksyncwire.TierDocs)
				w.adopt(outerT, "bsync", "ou_aw", "acc-aw", "ref-aw", 2*time.Hour)
				if _, err := w.svc.change(ctx, func(st *syncState) error {
					st.bot("bsync").Approval = larksyncwire.ApprovalAwaiting
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				st, err := w.svc.load(ctx)
				if err != nil {
					t.Fatal(err)
				}
				st.clearDegradedIfVerified("bsync")
				if got := st.approvalOf("bsync"); got != larksyncwire.ApprovalAwaiting {
					t.Fatalf("awaiting approval changed to %q", got)
				}
				hits.hit(op)
			case "degraded_cleared":
				w.addSyncBot(outerT, "bsync", "cli_b", larksyncwire.TierDocs)
				w.adopt(outerT, "bsync", "ou_dg", "acc-dg", "ref-dg", 2*time.Hour)
				if _, err := w.svc.change(ctx, func(st *syncState) error {
					st.bot("bsync").Approval = larksyncwire.ApprovalDegraded
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				st, err := w.svc.load(ctx)
				if err != nil {
					t.Fatal(err)
				}
				st.clearDegradedIfVerified("bsync")
				if got := st.approvalOf("bsync"); got != larksyncwire.ApprovalReady {
					t.Fatalf("degraded approval stayed %q, want ready", got)
				}
				hits.hit(op)
			}
		}
	})
	hits.require(t, "partial_recovery", "full_clean_clears", "overflow_unknown",
		"awaiting_untouched", "degraded_cleared")
}

// TestRapidLarkSyncAuthMeetingGrant checks pending auth expiry, device poll
// outcomes, meeting grant scope reuse, forwarded-page rejection and
// registration terminal states.
func TestRapidLarkSyncAuthMeetingGrant(t *testing.T) {
	outerT := t
	hits := newRapidHits()
	rapid.Check(t, func(t *rapid.T) {
		repeats := 1
		if testing.Short() {
			repeats = 5
		}
		for i := 0; i < repeats; i++ {
			op := rapid.SampledFrom([]string{
				"callback_wrong_owner", "poll_slowdown", "poll_slowdown_accumulates",
				"poll_denied", "owner_token_missing", "owner_token_ok",
			}).Draw(t, "op")
			w := newServiceWorld(outerT)
			ctx := context.Background()
			switch op {
			case "callback_wrong_owner":
				w.ua.exchange["code_wrong"] = larksyncwire.Token{AccessToken: "acc-o", RefreshToken: "ref-o", ExpiresAt: w.now().Add(2 * time.Hour), OpenID: "ou_other", TenantKey: "t1"}
				verifier, err := w.svc.seal("")
				if err != nil {
					t.Fatal(err)
				}
				link, err := w.svc.seal("https://accounts.example.com/authorize?state=st")
				if err != nil {
					t.Fatal(err)
				}
				if err := w.svc.putPending(ctx, syncBinding{Key: pendingKey(larksyncwire.PrimaryBot), BotID: larksyncwire.PrimaryBot, AuthState: "st", AuthVerifierEnc: verifier, AuthRedirect: "https://example.com/lark-oauth", AuthStartedAt: w.now(), AuthExpiresAt: w.now().Add(10 * time.Minute), AuthLinkEnc: link, AuthOwner: "ou_owner", AuthScopes: []string{MeetingScope}}); err != nil {
					t.Fatal(err)
				}
				if _, err := w.svc.callbackWithPurpose(ctx, "st", "code_wrong"); !errors.Is(err, errExchange) {
					t.Fatalf("wrong owner callback = %v, want errExchange", err)
				}
				st, err := w.svc.load(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if st.binding(pendingKey(larksyncwire.PrimaryBot)) != nil {
					t.Fatal("wrong owner grant kept pending binding")
				}
				hits.hit(op)
			case "poll_slowdown":
				w.ua.configure = larksyncwire.RedirectReport{MissingPatch: true, ConsoleURL: "https://open.feishu.cn/app"}
				out, err := w.svc.authorize(ctx, larksyncwire.PrimaryBot, "https://example.com/lark-oauth", larksyncwire.TierDocs)
				if err != nil || out.Mode != modeDevice {
					t.Fatalf("authorize = %+v, %v", out, err)
				}
				w.ua.devicePoll = []larksyncwire.DevicePoll{{Status: larksyncwire.DeviceSlowDown}}
				p, err := w.svc.pollDevice(ctx, larksyncwire.PrimaryBot)
				if err != nil || p.Interval != 10 {
					t.Fatalf("slowdown poll = %+v, %v", p, err)
				}
				if b := w.binding(outerT, pendingKey(larksyncwire.PrimaryBot)); b.AuthInterval != 10 {
					t.Fatalf("stored interval = %d, want 10", b.AuthInterval)
				}
				hits.hit(op)
			case "poll_slowdown_accumulates":
				w.ua.configure = larksyncwire.RedirectReport{MissingPatch: true, ConsoleURL: "https://open.feishu.cn/app"}
				out, err := w.svc.authorize(ctx, larksyncwire.PrimaryBot, "https://example.com/lark-oauth", larksyncwire.TierDocs)
				if err != nil || out.Mode != modeDevice {
					t.Fatalf("authorize = %+v, %v", out, err)
				}
				w.ua.devicePoll = []larksyncwire.DevicePoll{{Status: larksyncwire.DeviceSlowDown}, {Status: larksyncwire.DeviceSlowDown}}
				p1, err := w.svc.pollDevice(ctx, larksyncwire.PrimaryBot)
				if err != nil || p1.Interval != 10 {
					t.Fatalf("first slowdown poll = %+v, %v", p1, err)
				}
				p2, err := w.svc.pollDevice(ctx, larksyncwire.PrimaryBot)
				if err != nil || p2.Interval != 15 {
					t.Fatalf("second slowdown poll = %+v, %v; want 15", p2, err)
				}
				if b := w.binding(outerT, pendingKey(larksyncwire.PrimaryBot)); b.AuthInterval != 15 {
					t.Fatalf("stored interval = %d, want 15", b.AuthInterval)
				}
				hits.hit(op)
			case "poll_denied":
				w.ua.configure = larksyncwire.RedirectReport{MissingPatch: true, ConsoleURL: "https://open.feishu.cn/app"}
				if _, err := w.svc.authorize(ctx, larksyncwire.PrimaryBot, "https://example.com/lark-oauth", larksyncwire.TierDocs); err != nil {
					t.Fatal(err)
				}
				w.ua.devicePoll = []larksyncwire.DevicePoll{{Status: larksyncwire.DeviceDenied}}
				p, err := w.svc.pollDevice(ctx, larksyncwire.PrimaryBot)
				if err != nil || p.Done || p.Error == "" {
					t.Fatalf("denied poll = %+v, %v", p, err)
				}
				st, err := w.svc.load(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if st.binding(pendingKey(larksyncwire.PrimaryBot)) != nil {
					t.Fatal("denied device auth kept pending binding")
				}
				hits.hit(op)
			case "owner_token_missing":
				adoptWithMeeting(outerT, w, "ou_owner", "acc-m", "ref-m", 2*time.Hour)
				if tok, ok, err := w.svc.OwnerToken(ctx, "ou_owner", CalendarScope, ""); err != nil || ok || tok != "" {
					t.Fatalf("OwnerToken calendar = %q, %v, %v", tok, ok, err)
				}
				hits.hit(op)
			case "owner_token_ok":
				adoptWithMeeting(outerT, w, "ou_owner", "acc-m", "ref-m", 2*time.Hour)
				if tok, ok, err := w.svc.OwnerToken(ctx, "ou_owner", MeetingScope, ""); err != nil || !ok || tok != "acc-m" {
					t.Fatalf("OwnerToken meeting = %q, %v, %v", tok, ok, err)
				}
				hits.hit(op)
			}
		}
	})
	hits.require(t, "callback_wrong_owner", "poll_slowdown", "poll_slowdown_accumulates",
		"poll_denied", "owner_token_missing", "owner_token_ok")

	rapid.Check(t, func(t *rapid.T) {
		repeats := 1
		if testing.Short() {
			repeats = 5
		}
		for i := 0; i < repeats; i++ {
			op := rapid.SampledFrom([]string{
				"ask_joined", "ask_done_not_enabled", "reg_done", "reg_region_switch",
				"reg_failed_kept", "pending_pruned",
			}).Draw(t, "op")
			w := newServiceWorld(outerT)
			ctx := context.Background()
			switch op {
			case "ask_joined":
				w.svc.ownerPoll = 10 * time.Millisecond
				askCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				w.host.runCtx = askCtx
				link1, err := w.svc.AskOwner(askCtx, "ou_owner", [][]string{{MeetingScope}}, nil)
				if err != nil || link1 == "" {
					t.Fatalf("first AskOwner = %q, %v", link1, err)
				}
				link2, err := w.svc.AskOwner(askCtx, "ou_owner", [][]string{{MeetingScope}}, nil)
				if err != nil || link2 != link1 {
					t.Fatalf("second AskOwner = %q, %v; want %q", link2, err, link1)
				}
				hits.hit(op)
			case "ask_done_not_enabled":
				w.svc.ownerPoll = 10 * time.Millisecond
				w.ua.mu.Lock()
				w.ua.devicePoll = []larksyncwire.DevicePoll{
					{Status: larksyncwire.DevicePending},
					{Status: larksyncwire.DeviceDone, Token: larksyncwire.Token{AccessToken: "acc-meet", RefreshToken: "ref-meet",
						ExpiresAt: w.now().Add(2 * time.Hour), OpenID: "ou_owner", TenantKey: "t1", Name: "Owner",
						Scopes: []string{MeetingScope, scopeOffline}}},
				}
				w.ua.mu.Unlock()
				told := make(chan struct{}, 1)
				if _, err := w.svc.AskOwner(ctx, "ou_owner", [][]string{{MeetingScope}}, func() { told <- struct{}{} }); err != nil {
					t.Fatal(err)
				}
				select {
				case <-told:
				case <-time.After(5 * time.Second):
					t.Fatal("owner grant was not adopted")
				}
				st, err := w.svc.load(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var found bool
				for _, b := range st.bindings {
					if b.BotID == larksyncwire.PrimaryBot && !b.pending() {
						found = true
						if b.Enabled {
							t.Fatalf("meeting grant enabled daily sync: %+v", b)
						}
					}
				}
				if !found {
					t.Fatal("meeting grant binding missing")
				}
				hits.hit(op)
			case "reg_done":
				w.addSyncBot(outerT, "bsync", "cli_old", larksyncwire.TierDocs)
				if _, err := w.svc.beginRegistration(ctx, "bsync", larksyncwire.TierDocs, "feishu", ""); err != nil {
					t.Fatal(err)
				}
				w.reg.polls = []botcard.RegisterTicket{{Status: botcard.RegisterDone, AppID: "app1", AppSecret: "sec", Brand: "feishu"}}
				p, err := w.svc.pollRegistration(ctx, "bsync")
				if err != nil || !p.Done {
					t.Fatalf("registration done = %+v, %v", p, err)
				}
				st, err := w.svc.load(ctx)
				if err != nil {
					t.Fatal(err)
				}
				b := st.bot("bsync")
				if b == nil || b.AppID != "app1" || b.Approval != larksyncwire.ApprovalReady {
					t.Fatalf("registered bot = %+v", b)
				}
				hits.hit(op)
			case "reg_region_switch":
				w.addSyncBot(outerT, "bsync", "cli_old", larksyncwire.TierDocs)
				if _, err := w.svc.beginRegistration(ctx, "bsync", larksyncwire.TierDocs, "feishu", ""); err != nil {
					t.Fatal(err)
				}
				w.reg.polls = []botcard.RegisterTicket{
					{Status: botcard.RegisterPending, Brand: "lark"},
					{Status: botcard.RegisterDone, AppID: "app1", AppSecret: "sec", Brand: "lark"},
				}
				p1, err := w.svc.pollRegistration(ctx, "bsync")
				if err != nil || p1.Done {
					t.Fatalf("region switch pending poll = %+v, %v", p1, err)
				}
				st, err := w.svc.load(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if b := st.bot("bsync"); b == nil || b.Registration == nil || b.Registration.Region != "lark" {
					t.Fatalf("registration region after switch = %+v", b)
				}
				p2, err := w.svc.pollRegistration(ctx, "bsync")
				if err != nil || !p2.Done {
					t.Fatalf("region switch done poll = %+v, %v", p2, err)
				}
				st, err = w.svc.load(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if b := st.bot("bsync"); b == nil || b.AppID != "app1" || b.Domain != "lark" {
					t.Fatalf("region switch registered bot = %+v", b)
				}
				hits.hit(op)
			case "reg_failed_kept":
				w.addSyncBot(outerT, "bsync", "cli_old", larksyncwire.TierDocs)
				if _, err := w.svc.beginRegistration(ctx, "bsync", larksyncwire.TierDocs, "feishu", ""); err != nil {
					t.Fatal(err)
				}
				w.reg.polls = []botcard.RegisterTicket{{Status: botcard.RegisterFailed, ErrorText: "denied"}}
				p, err := w.svc.pollRegistration(ctx, "bsync")
				if err != nil || p.Done || p.Error == "" {
					t.Fatalf("failed registration = %+v, %v", p, err)
				}
				p2, err := w.svc.pollRegistration(ctx, "bsync")
				if err != nil || p2.Done || p2.Error == "" {
					t.Fatalf("terminal registration not kept = %+v, %v", p2, err)
				}
				hits.hit(op)
			case "pending_pruned":
				if err := w.svc.putPending(ctx, syncBinding{Key: pendingKey(larksyncwire.PrimaryBot), BotID: larksyncwire.PrimaryBot, AuthStartedAt: w.now().Add(-staleAuth - time.Minute)}); err != nil {
					t.Fatal(err)
				}
				w.svc.remind(ctx)
				st, err := w.svc.load(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if st.binding(pendingKey(larksyncwire.PrimaryBot)) != nil {
					t.Fatal("expired pending binding was kept")
				}
				hits.hit(op)
			}
		}
	})
	hits.require(t, "ask_joined", "ask_done_not_enabled", "reg_done",
		"reg_region_switch", "reg_failed_kept", "pending_pruned")
}
