//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPreparedApproval75sReleaseStalenessAndLateExecution(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft := newFleetTestNoStore(t)
		preparedTestConversation(ft)

		var applies atomic.Int32
		ix := proto.Interaction{
			ID:            "ix_mail_detach",
			MachineID:     "mac",
			SessionID:     "s1",
			Kind:          proto.IxPermission,
			ToolName:      "mail_send",
			Summary:       "Send email to someone@example.com",
			DecisionClass: proto.DecisionOutward,
			OutwardWrite:  true,
			CreatedAt:     time.Now().UTC(),
			ExpiresAt:     time.Now().Add(15 * time.Minute).UTC(),
		}
		ft.f.mu.Lock()
		if ft.f.known == nil {
			ft.f.known = map[string]bool{}
		}
		ft.f.known["s1"] = true
		ft.f.mu.Unlock()

		done := make(chan preparedTestResult, 1)
		go func() {
			out, err := ft.s.waitPreparedCard(context.Background(), ix, approvalops.Operation{
				Apply: func(context.Context, proto.Resolution) (string, error) {
					applies.Add(1)
					return "Mail sent to someone@example.com.", nil
				},
			})
			done <- preparedTestResult{out: out, err: err}
		}()
		ft.waitPending(1)

		// At 70s: still within the 75-second initial wait, turn not released yet.
		elapse(70 * time.Second)
		select {
		case got := <-done:
			t.Fatalf("tool call returned before 75s initial wait: %+v", got)
		default:
		}

		// Past 75s: turn releases cleanly with WaitingText, card remains pending for 24h.
		elapse(6 * time.Second)
		first := awaitPreparedTest(t, done)
		if first.err != nil || !first.out.Clarifying || first.out.Text != approvalops.WaitingText {
			t.Fatalf("after 75s result = %+v, %v; want WaitingText", first.out, first.err)
		}
		pending := ft.s.pendingInteractions()
		if len(pending) != 1 || pending[0].ID != "ix_mail_detach" {
			t.Fatalf("pending cards after 75s = %+v", pending)
		}
		if left := time.Until(pending[0].ExpiresAt); left < 23*time.Hour+50*time.Minute {
			t.Fatalf("retained window = %v, want ~24h", left)
		}
		// Under 1 hour old: no staleness notice yet.
		if strings.Contains(pending[0].Summary, "小时前起草") || strings.Contains(pending[0].Summary, "Drafted") {
			t.Fatalf("unexpected staleness notice before 1h: %q", pending[0].Summary)
		}

		// Advance past 1 hour since creation: pending card and hub broadcast must mark drafted age.
		elapse(time.Hour)
		pending = ft.s.pendingInteractions()
		if len(pending) != 1 || !strings.Contains(pending[0].Summary, "这是 1 小时前起草的") {
			t.Fatalf("pending summary after 1h = %q, want 1-hour staleness notice", pending[0].Summary)
		}
		if card, _ := toldCard(ft, "ix_mail_detach"); !strings.Contains(card.Summary, "这是 1 小时前起草的") {
			t.Fatalf("hub-broadcast card after 1h = %q, want 1-hour staleness notice", card.Summary)
		}

		// Advance 2 more hours (3 hours total): updates to 3 hours without duplicating 1-hour prefix.
		elapse(2 * time.Hour)
		pending = ft.s.pendingInteractions()
		if len(pending) != 1 || !strings.Contains(pending[0].Summary, "这是 3 小时前起草的") {
			t.Fatalf("pending summary after 3h = %q, want 3-hour staleness notice", pending[0].Summary)
		}
		if strings.Contains(pending[0].Summary, "这是 1 小时前起草的") {
			t.Fatalf("stale 1-hour notice duplicated in summary: %q", pending[0].Summary)
		}
		if card, _ := toldCard(ft, "ix_mail_detach"); !strings.Contains(card.Summary, "这是 3 小时前起草的") {
			t.Fatalf("hub-broadcast card after 3h = %q, want 3-hour staleness notice", card.Summary)
		}

		// Confirm after 3 hours: executes once and delivers result back to originating conversation.
		allow := true
		if err := ft.s.resolve("ix_mail_detach", proto.Resolution{Allow: &allow}); err != nil {
			t.Fatalf("late resolve failed: %v", err)
		}
		if applies.Load() != 1 {
			t.Fatalf("apply count = %d, want 1", applies.Load())
		}
		ft.waitPending(0)
		result := waitApprovalResult(t, ft, "ix_mail_detach")
		if !strings.Contains(result, "Mail sent to someone@example.com.") {
			t.Fatalf("delivered approval result = %q, want send result", result)
		}
	})
}

func TestPreparedApproval24hExpiryAndStrictDeadlineCheck(t *testing.T) {
	t.Run("24h waiting window expires without applying", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			preparedTestConversation(ft)

			var applies atomic.Int32
			done := startShortPrepared(t, ft, "ix_24h_expire", 15*time.Minute, func(context.Context, proto.Resolution) (string, error) {
				applies.Add(1)
				return "unexpected", nil
			})
			elapse(76 * time.Second)
			if first := awaitPreparedTest(t, done); first.err != nil || first.out.Text != approvalops.WaitingText {
				t.Fatalf("after 75s = %+v, %v", first.out, first.err)
			}
			// Still pending at 23h59m.
			elapse(23*time.Hour + 59*time.Minute)
			if got := ft.s.pendingInteractions(); len(got) != 1 || !strings.Contains(got[0].Summary, "这是 24 小时前起草的") {
				t.Fatalf("pending at 23h59m = %+v", got)
			}
			// Past 24h: expires, never applies, late resolve rejected, expiry delivered to conversation.
			elapse(2 * time.Minute)
			ft.waitPending(0)
			allow := true
			if err := ft.s.resolve("ix_24h_expire", proto.Resolution{Allow: &allow}); err == nil {
				t.Fatal("late resolve after 24h expiry succeeded")
			}
			if applies.Load() != 0 {
				t.Fatalf("expired card applied %d times", applies.Load())
			}
			result := waitApprovalResult(t, ft, "ix_24h_expire")
			if !strings.Contains(result, "expired") || !strings.Contains(result, "nothing was executed") {
				t.Fatalf("expiry result = %q", result)
			}
		})
	})

	t.Run("resolve after deadline before timer fires is rejected", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			preparedTestConversation(ft)
			var applies atomic.Int32
			done := startShortPrepared(t, ft, "ix_deadline_race", 15*time.Minute, func(context.Context, proto.Resolution) (string, error) {
				applies.Add(1)
				return "unexpected", nil
			})
			elapse(76 * time.Second)
			awaitPreparedTest(t, done)

			// Simulate a delayed timer callback: deadline has already elapsed while timer is stopped.
			ft.s.fleet.mu.Lock()
			p := ft.s.fleet.interactions["ix_deadline_race"]
			p.prepared.DecisionTimer.Stop()
			p.prepared.DecisionDeadline = time.Now().Add(-time.Second).UTC()
			ft.s.fleet.mu.Unlock()

			allow := true
			err := ft.s.resolve("ix_deadline_race", proto.Resolution{Allow: &allow})
			if !errors.Is(err, errNotPending) {
				t.Fatalf("resolve past deadline err = %v, want errNotPending", err)
			}
			if applies.Load() != 0 {
				t.Fatalf("past-deadline card applied %d times", applies.Load())
			}
			ft.waitPending(0)
		})
	})
}

func TestPreparedApprovalStalenessNoticeLocales(t *testing.T) {
	for _, tc := range []struct {
		locale string
		hours  int
		want   string
	}{
		{"zh-Hans", 1, "这是 1 小时前起草的"},
		{"zh-Hans", 5, "这是 5 小时前起草的"},
		{"en", 1, "Drafted 1 hour ago."},
		{"en", 3, "Drafted 3 hours ago."},
		{"ja", 1, "これは1時間前に作成されました"},
		{"ja", 4, "これは4時間前に作成されました"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ft := newFleetTestNoStore(t)
				ft.f.mu.Lock()
				ft.f.hello.Locale = tc.locale
				ft.f.mu.Unlock()
				preparedTestConversation(ft)

				done := startShortPrepared(t, ft, "ix_locale_"+tc.locale, 15*time.Minute, func(context.Context, proto.Resolution) (string, error) {
					return "done", nil
				})
				elapse(76 * time.Second)
				awaitPreparedTest(t, done)

				elapse(time.Duration(tc.hours) * time.Hour)
				pending := ft.s.pendingInteractions()
				if len(pending) != 1 || !strings.Contains(pending[0].Summary, tc.want) {
					t.Fatalf("locale %s (%dh) summary = %q, want %q", tc.locale, tc.hours, pending[0].Summary, tc.want)
				}
				allow := true
				if err := ft.s.resolve("ix_locale_"+tc.locale, proto.Resolution{Allow: &allow}); err != nil {
					t.Fatal(err)
				}
				ft.waitPending(0)
			})
		})
	}
}

func TestPreparedApprovalExecutionErrorSurfacesUncertainWithoutRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft := newFleetTestNoStore(t)
		preparedTestConversation(ft)

		var applies atomic.Int32
		done := startShortPrepared(t, ft, "ix_apply_uncertain", 15*time.Minute, func(context.Context, proto.Resolution) (string, error) {
			applies.Add(1)
			return "", errors.New("connection reset after write")
		})
		elapse(76 * time.Second)
		if first := awaitPreparedTest(t, done); first.err != nil || first.out.Text != approvalops.WaitingText {
			t.Fatalf("after 75s = %+v, %v", first.out, first.err)
		}
		allow := true
		if err := ft.s.resolve("ix_apply_uncertain", proto.Resolution{Allow: &allow}); err != nil {
			t.Fatalf("resolve failed: %v", err)
		}
		if applies.Load() != 1 {
			t.Fatalf("apply count = %d, want 1 (must not retry uncertain execution)", applies.Load())
		}
		ft.waitPending(0)
		result := waitApprovalResult(t, ft, "ix_apply_uncertain")
		for _, want := range []string{"ix_apply_uncertain", "uncertain", "connection reset after write"} {
			if !strings.Contains(result, want) {
				t.Errorf("uncertain execution result = %q, want %q", result, want)
			}
		}
	})
}
