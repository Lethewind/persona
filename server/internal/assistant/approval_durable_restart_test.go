//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func preparedRestartHarness(t *testing.T, st Store, f *fakeHub, d *fleetDevs, order string) *Service {
	t.Helper()
	s := newRestartedService(t, Options{
		Hub:     f,
		Devices: d,
		Store:   func() Store { return st },
		Logf:    testLogf(t),
	})
	ctx := context.Background()
	if order == "scheduler_first" {
		s.recoverApprovalJournals(ctx)
		s.restoreInteractions(ctx)
	} else {
		s.restoreInteractions(ctx)
		s.recoverApprovalJournals(ctx)
	}
	return s
}

func TestPreparedSettingsCardSurvivesRestartAndAppliesOnce(t *testing.T) {
	for _, order := range []string{"scheduler_first", "reconnect_first"} {
		runBubble(t, order, func(t *testing.T) {
			ft := newFleetTest(t)
			preparedTestConversation(ft)

			resCh := make(chan proto.ToolResult, 1)
			go func() {
				resCh <- ft.s.toolPersonaSettings(context.Background(),
					ToolCall{MachineID: "mac", SessionID: "s1", Name: "persona_settings"},
					json.RawMessage(`{"action":"set","key":"assistant.notes","value":"prefer morning meetings"}`),
				)
			}()
			card := ft.waitPending(1)[0]

			// Release the calling turn after 75s; card stays pending for 24h.
			elapse(76 * time.Second)
			res := <-resCh
			if res.IsError || len(res.Content) == 0 || res.Content[0].Text != approvalops.WaitingText {
				t.Fatalf("75s release tool result = %+v, want WaitingText", res)
			}
			pendingBefore := ft.s.pendingInteractions()
			if len(pendingBefore) != 1 || pendingBefore[0].ID != card.ID {
				t.Fatalf("pending before restart = %+v", pendingBefore)
			}
			deadlineBefore := pendingBefore[0].ExpiresAt
			if left := time.Until(deadlineBefore); left < 23*time.Hour+50*time.Minute {
				t.Fatalf("waiting window before restart = %v, want ~24h", left)
			}

			// Stop the crashed manager's timers before advancing time and restarting.
			ft.s.fleet.mu.Lock()
			if p := ft.s.fleet.interactions[card.ID]; p != nil && p.prepared != nil {
				stopPreparedTimersLocked(p.prepared)
			}
			ft.s.fleet.mu.Unlock()

			// Two hours pass while the manager is restarted: remaining TTL must stay ~22h
			// (not reset to 24h), and the restored card must show the >1h drafted-age notice.
			elapse(2 * time.Hour)

			st := &restoreMem{fleetMem: ft.st}
			restarted := preparedRestartHarness(t, st, ft.f, ft.d, order)

			pendingAfter := restarted.pendingInteractions()
			if len(pendingAfter) != 1 || pendingAfter[0].ID != card.ID {
				t.Fatalf("restored pending cards = %+v, want %s", pendingAfter, card.ID)
			}
			if !pendingAfter[0].ExpiresAt.Equal(deadlineBefore) {
				t.Fatalf("restored ExpiresAt = %v, want preserved %v", pendingAfter[0].ExpiresAt, deadlineBefore)
			}
			if left := time.Until(pendingAfter[0].ExpiresAt); left < 21*time.Hour+50*time.Minute || left > 22*time.Hour+5*time.Minute {
				t.Fatalf("remaining TTL after 2h restart = %v, want ~22h", left)
			}
			if !strings.Contains(pendingAfter[0].Summary, "这是 2 小时前起草的") {
				t.Fatalf("restored summary missing drafted-age notice: %q", pendingAfter[0].Summary)
			}
			rec, err := st.InteractionRecord(context.Background(), card.ID)
			if err != nil || rec == nil || rec.Status != "pending" {
				t.Fatalf("stored interaction after restart = %+v, err=%v; want pending", rec, err)
			}

			// Duplicate concurrent owner confirmations: exactly one wins and applies.
			allow := true
			errs := make(chan error, 2)
			for range 2 {
				go func() {
					errs <- restarted.resolve(card.ID, proto.Resolution{Allow: &allow})
				}()
			}
			e1, e2 := <-errs, <-errs
			if !((e1 == nil && e2 != nil) || (e2 == nil && e1 != nil)) {
				t.Fatalf("duplicate concurrent resolve = (%v, %v), want exactly one winner", e1, e2)
			}

			if got := restarted.notes(context.Background()); got != "prefer morning meetings" {
				t.Fatalf("persisted assistant.notes after restart confirmation = %q, want %q", got, "prefer morning meetings")
			}
			delivered := waitFakeApprovalResult(t, ft.f, card.ID)
			if !strings.Contains(delivered, "applied") || !strings.Contains(delivered, "updated") {
				t.Fatalf("delivered result to originating conversation = %q", delivered)
			}
		})
	}
}

func TestPreparedSettingsCardExpiredWhileDownIsNotRestored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ft := newFleetTest(t)
		preparedTestConversation(ft)

		resCh := make(chan proto.ToolResult, 1)
		go func() {
			resCh <- ft.s.toolPersonaSettings(context.Background(),
				ToolCall{MachineID: "mac", SessionID: "s1", Name: "persona_settings"},
				json.RawMessage(`{"action":"set","key":"assistant.notes","value":"expired note"}`),
			)
		}()
		card := ft.waitPending(1)[0]
		elapse(76 * time.Second)
		<-resCh

		ft.s.fleet.mu.Lock()
		if p := ft.s.fleet.interactions[card.ID]; p != nil && p.prepared != nil {
			stopPreparedTimersLocked(p.prepared)
		}
		ft.s.fleet.mu.Unlock()

		// Advance past the 24h waiting window while manager is down.
		elapse(24*time.Hour + time.Minute)

		st := &restoreMem{fleetMem: ft.st}
		restarted := preparedRestartHarness(t, st, ft.f, ft.d, "reconnect_first")
		if pending := restarted.pendingInteractions(); len(pending) != 0 {
			t.Fatalf("expired card restored as pending: %+v", pending)
		}
		allow := true
		if err := restarted.resolve(card.ID, proto.Resolution{Allow: &allow}); !errors.Is(err, errNotPending) {
			t.Fatalf("resolve on expired card = %v, want errNotPending", err)
		}
		if got := restarted.notes(context.Background()); got != "" {
			t.Fatalf("expired card modified assistant.notes = %q", got)
		}
	})
}

func TestPreparedApprovalsRestartPostgres(t *testing.T) {
	for _, order := range []string{"scheduler_first", "reconnect_first"} {
		for _, scenario := range []string{"confirm", "deny", "applying", "executing", "expired", "stale"} {
			t.Run(order+"/"+scenario, func(t *testing.T) {
				ctx := context.Background()
				database := managerDB(t)

				oldWait := approvalInitialWait
				approvalInitialWait = 20 * time.Millisecond
				t.Cleanup(func() { approvalInitialWait = oldWait })

				ft := newFleetTestOn(t, database)
				preparedTestConversation(ft)

				resCh := make(chan proto.ToolResult, 1)
				go func() {
					resCh <- ft.s.toolPersonaSettings(ctx,
						ToolCall{MachineID: "mac", SessionID: "s1", Name: "persona_settings"},
						json.RawMessage(`{"action":"set","key":"assistant.notes","value":"postgres durable note"}`),
					)
				}()
				card := ft.waitPending(1)[0]
				res := <-resCh
				if res.IsError || len(res.Content) == 0 || res.Content[0].Text != approvalops.WaitingText {
					t.Fatalf("detach tool result = %+v, want WaitingText", res)
				}

				ft.s.fleet.mu.Lock()
				liveCard := ft.s.fleet.interactions[card.ID]
				deadline := liveCard.ix.ExpiresAt
				stopPreparedTimersLocked(liveCard.prepared)
				ft.s.fleet.mu.Unlock()

				switch scenario {
				case "applying":
					if err := ft.s.approvalJournalApplying(ctx, liveCard.ix); err != nil {
						t.Fatal(err)
					}
				case "executing":
					// Simulate a crash right after the atomic DB claim (pending -> executing),
					// before Apply finishes or writes a terminal outcome.
					claimed, state, claimErr := database.ClaimPreparedApprovalExecution(ctx, card.ID, liveCard.ix.CreatedAt, time.Now().UTC())
					if claimErr != nil || !claimed || state != db.PreparedApprovalExecuting {
						t.Fatalf("ClaimPreparedApprovalExecution = (%v, %q, %v)", claimed, state, claimErr)
					}
				case "expired":
					expired := time.Now().Add(-time.Second).UTC()
					if err := database.UpdateInteractionDeadline(ctx, card.ID, liveCard.ix.CreatedAt, expired); err != nil {
						t.Fatal(err)
					}
				case "stale":
					if _, err := ft.s.updateSettings(ctx, func(v *Settings) error {
						other := "changed concurrently"
						v.Notes = &other
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}

				restarted := preparedRestartHarness(t, database, ft.f, ft.d, order)
				pending := restarted.pendingInteractions()
				rec, err := database.InteractionRecord(ctx, card.ID)
				if err != nil || rec == nil {
					t.Fatalf("reload interaction: rec=%+v err=%v", rec, err)
				}

				if scenario == "applying" || scenario == "executing" || scenario == "expired" {
					if len(pending) != 0 {
						t.Fatalf("scenario %s left pending cards: %+v", scenario, pending)
					}
					if got := restarted.notes(ctx); got != "" {
						t.Fatalf("scenario %s unexpectedly applied setting: %q", scenario, got)
					}
					result := waitFakeApprovalResult(t, ft.f, card.ID)
					if scenario == "applying" || scenario == "executing" {
						if rec.Status != "failed" || !strings.Contains(result, "uncertain") {
							t.Fatalf("%s recovery: status=%q result=%q", scenario, rec.Status, result)
						}
						if scenario == "executing" {
							gotState, _, _, _, found, err := database.GetPreparedApproval(ctx, card.ID)
							if err != nil || !found || gotState != db.PreparedApprovalFailed {
								t.Fatalf("prepared_approvals state after executing crash = (%q, found=%v, err=%v), want failed", gotState, found, err)
							}
						}
					} else {
						if rec.Status == "pending" {
							t.Fatalf("expired interaction still pending: %+v", rec)
						}
					}
					return
				}

				if len(pending) != 1 || pending[0].ID != card.ID || !pending[0].ExpiresAt.Equal(deadline) || rec.Status != "pending" {
					t.Fatalf("restored pending=%+v rec=%+v want pending with deadline %v", pending, rec, deadline)
				}

				allow := scenario != "deny"
				if err := restarted.resolve(card.ID, proto.Resolution{Allow: &allow}); (scenario == "stale") != errors.Is(err, errNotPending) || (scenario != "stale" && err != nil) {
					t.Fatalf("resolve after restart (%s) err = %v", scenario, err)
				}
				result := waitFakeApprovalResult(t, ft.f, card.ID)
				switch scenario {
				case "confirm":
					if got := restarted.notes(ctx); got != "postgres durable note" {
						t.Fatalf("confirm did not apply note: %q", got)
					}
					if !strings.Contains(result, "applied") {
						t.Fatalf("confirm result = %q", result)
					}
				case "deny":
					if got := restarted.notes(ctx); got != "" {
						t.Fatalf("deny mutated note: %q", got)
					}
					if !strings.Contains(result, "denied") {
						t.Fatalf("deny result = %q", result)
					}
				case "stale":
					if got := restarted.notes(ctx); got != "changed concurrently" {
						t.Fatalf("stale approval overwrote note: %q", got)
					}
					if !strings.Contains(result, "stale") {
						t.Fatalf("stale result = %q", result)
					}
				}
			})
		}
	}
}

type durableExtStub struct {
	ExtensionTools
	execCount atomic.Int32
	execFn    func(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error)
}

func (*durableExtStub) AgentTools(context.Context, bool) ([]proto.Tool, []proto.Tool) {
	return nil, nil
}
func (*durableExtStub) CallTool(context.Context, string, string, string, json.RawMessage, bool) (proto.ToolResult, bool) {
	return proto.ToolResult{}, false
}
func (*durableExtStub) ConnectorTool(string) bool      { return false }
func (*durableExtStub) ToolAccess(string) (bool, bool) { return false, false }
func (*durableExtStub) AssistantSummary(context.Context, string, string) (string, bool) {
	return "", false
}
func (*durableExtStub) AssistantLark(context.Context) (proto.AssistantLark, error) {
	return proto.AssistantLark{}, nil
}
func (*durableExtStub) AnswerComputerElicit(context.Context, string, json.RawMessage) (map[string]any, error) {
	return nil, nil
}
func (*durableExtStub) RecordNodeSent(context.Context, string, json.RawMessage) (any, error) {
	return nil, nil
}
func (*durableExtStub) MailAttachment(context.Context, proto.MailAttachmentRequest) (proto.MailAttachment, error) {
	return proto.MailAttachment{}, nil
}
func (e *durableExtStub) ExecuteDurableApproval(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	e.execCount.Add(1)
	if e.execFn != nil {
		return e.execFn(ctx, d, r)
	}
	return "Sent " + d.ToolName() + ".", nil
}

func TestPreparedExtmgrConnectorCardSurvivesRestartAndInterruptedCrashFailsClosed(t *testing.T) {
	runBubble(t, "mail_send survives restart, shows staleness, and executes once on fresh extension", func(t *testing.T) {
		ft := newFleetTest(t)
		preparedTestConversation(ft)

		ext1 := &durableExtStub{}
		ft.s.SetExtensions(ext1)

		d, err := approvalops.NewDurable(approvalops.FamilyExtConnector, "mail_send",
			json.RawMessage(`{"account_id":"acc1","to":[{"email":"someone@example.com"}],"subject":"Hello","text":"Body"}`))
		if err != nil {
			t.Fatal(err)
		}
		d = d.WithOrigin("mac", "s1").WithPolicy(proto.DecisionOutward, true, false)

		var oldClosureCalls atomic.Int32
		ix := proto.Interaction{
			ID:            "ix_mail_restart",
			MachineID:     "mac",
			SessionID:     "s1",
			Kind:          proto.IxPermission,
			ToolName:      "mail_send",
			Summary:       "Send email to someone@example.com",
			DecisionClass: proto.DecisionOutward,
			OutwardWrite:  true,
			Private:       true,
			CreatedAt:     time.Now().UTC(),
			ExpiresAt:     time.Now().Add(15 * time.Minute).UTC(),
		}
		done := make(chan preparedTestResult, 1)
		go func() {
			out, err := ft.s.AskPreparedCard(context.Background(), ix, approvalops.Operation{
				Denied:     "The user declined mail_send.",
				Unanswered: "mail_send did not run.",
				Durable:    &d,
				Apply: func(context.Context, proto.Resolution) (string, error) {
					oldClosureCalls.Add(1)
					return "old closure should not run after restart", nil
				},
			})
			done <- preparedTestResult{out: out, err: err}
		}()
		ft.waitPending(1)

		// 75s detach releases turn.
		elapse(76 * time.Second)
		first := awaitPreparedTest(t, done)
		if first.err != nil || !first.out.Clarifying || first.out.Text != approvalops.WaitingText {
			t.Fatalf("after 75s = %+v, %v", first.out, first.err)
		}
		ft.s.fleet.mu.Lock()
		stopPreparedTimersLocked(ft.s.fleet.interactions[ix.ID].prepared)
		ft.s.fleet.mu.Unlock()

		// Advance 3 hours and restart with a brand-new Service and extension instance.
		elapse(3 * time.Hour)
		st := &restoreMem{fleetMem: ft.st}
		ext2 := &durableExtStub{}
		restarted := newRestartedService(t, Options{Hub: ft.f, Devices: ft.d, Store: func() Store { return st }, Logf: testLogf(t)})
		restarted.SetExtensions(ext2)
		restarted.restoreInteractions(context.Background())
		restarted.recoverApprovalJournals(context.Background())

		pending := restarted.pendingInteractions()
		if len(pending) != 1 || pending[0].ID != ix.ID {
			t.Fatalf("restored pending = %+v", pending)
		}
		if !strings.Contains(pending[0].Summary, "这是 3 小时前起草的") {
			t.Fatalf("restored mail_send summary = %q, want 3h drafted-age notice", pending[0].Summary)
		}
		// Remembered grant must be rejected for private/prepared cards.
		allow := true
		if err := restarted.resolve(ix.ID, proto.Resolution{Allow: &allow, Remembered: true}); err == nil {
			t.Fatal("remembered Allow succeeded on restored private mail_send card")
		}
		if ext2.execCount.Load() != 0 {
			t.Fatalf("remembered Allow ran executor %d times", ext2.execCount.Load())
		}

		// Fresh owner Allow executes ONCE via ext2 (not old closure).
		if err := restarted.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatalf("owner Allow after restart failed: %v", err)
		}
		if oldClosureCalls.Load() != 0 || ext1.execCount.Load() != 0 || ext2.execCount.Load() != 1 {
			t.Fatalf("execution counts: oldClosure=%d ext1=%d ext2=%d, want 0/0/1",
				oldClosureCalls.Load(), ext1.execCount.Load(), ext2.execCount.Load())
		}
		delivered := waitFakeApprovalResult(t, ft.f, ix.ID)
		if !strings.Contains(delivered, "Sent mail_send.") {
			t.Fatalf("delivered result = %q", delivered)
		}
	})

	runBubble(t, "crash mid-execution before detach never auto-resends and reports uncertain", func(t *testing.T) {
		ft := newFleetTest(t)
		preparedTestConversation(ft)

		ext1 := &durableExtStub{}
		ft.s.SetExtensions(ext1)

		d, err := approvalops.NewDurable(approvalops.FamilyExtConnector, "mail_send",
			json.RawMessage(`{"account_id":"acc1","to":[{"email":"someone@example.com"}],"subject":"Urgent","text":"Do not duplicate"}`))
		if err != nil {
			t.Fatal(err)
		}
		ix := proto.Interaction{
			ID:            "ix_mid_exec_crash",
			MachineID:     "mac",
			SessionID:     "s1",
			Kind:          proto.IxPermission,
			ToolName:      "mail_send",
			Summary:       "Send urgent email",
			DecisionClass: proto.DecisionOutward,
			OutwardWrite:  true,
			CreatedAt:     time.Now().UTC(),
			ExpiresAt:     time.Now().Add(15 * time.Minute).UTC(),
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = ft.s.AskPreparedCard(context.Background(), ix, approvalops.Operation{
				Durable: &d,
				Apply: func(context.Context, proto.Resolution) (string, error) {
					return "never called", nil
				},
			})
		}()
		live := ft.waitPending(1)[0]

		// Simulate crash right after atomic execution claim (during initial wait, before detach!).
		claimed, state, err := ft.st.ClaimPreparedApprovalExecution(context.Background(), live.ID, live.CreatedAt, time.Now().UTC())
		if err != nil || !claimed || state != db.PreparedApprovalExecuting {
			t.Fatalf("claim = (%v, %q, %v)", claimed, state, err)
		}
		ft.s.fleet.mu.Lock()
		crashed := ft.s.fleet.interactions[live.ID].prepared
		stopPreparedTimersLocked(crashed)
		close(crashed.Release) // release crashed process's goroutine cleanly inside synctest bubble without mutating store
		ft.s.fleet.mu.Unlock()
		<-done

		st := &restoreMem{fleetMem: ft.st}
		ext2 := &durableExtStub{}
		restarted := newRestartedService(t, Options{Hub: ft.f, Devices: ft.d, Store: func() Store { return st }, Logf: testLogf(t)})
		restarted.SetExtensions(ext2)
		restarted.restoreInteractions(context.Background())
		restarted.recoverApprovalJournals(context.Background())

		if pending := restarted.pendingInteractions(); len(pending) != 0 {
			t.Fatalf("interrupted executing card restored as pending: %+v", pending)
		}
		if ext2.execCount.Load() != 0 {
			t.Fatalf("interrupted execution auto-retried %d times", ext2.execCount.Load())
		}
		rec, err := st.InteractionRecord(context.Background(), live.ID)
		if err != nil || rec == nil || rec.Status != "failed" {
			t.Fatalf("interrupted interaction record = %+v, err=%v; want failed", rec, err)
		}
		gotState, _, _, _, found, err := st.GetPreparedApproval(context.Background(), live.ID)
		if err != nil || !found || gotState != db.PreparedApprovalFailed {
			t.Fatalf("prepared_approvals state = (%q, found=%v, err=%v), want failed", gotState, found, err)
		}
		delivered := waitFakeApprovalResult(t, ft.f, live.ID)
		if !strings.Contains(delivered, "uncertain") {
			t.Fatalf("delivered interrupted notice = %q, want uncertain", delivered)
		}
	})

	runBubble(t, "restart before 75s detach promotes to remaining 24h window", func(t *testing.T) {
		ft := newFleetTest(t)
		preparedTestConversation(ft)

		ext1 := &durableExtStub{}
		ft.s.SetExtensions(ext1)

		d, err := approvalops.NewDurable(approvalops.FamilyExtConnector, "mail_move",
			json.RawMessage(`{"account_id":"acc1","mailbox":"INBOX","to":"archive","uid":7,"uid_validity":2}`))
		if err != nil {
			t.Fatal(err)
		}
		created := time.Now().UTC()
		ix := proto.Interaction{
			ID:            "ix_pre_detach_restart",
			MachineID:     "mac",
			SessionID:     "s1",
			Kind:          proto.IxPermission,
			ToolName:      "mail_move",
			Summary:       "Move email to Archive",
			DecisionClass: proto.DecisionOwnerKnows,
			CreatedAt:     created,
			ExpiresAt:     created.Add(15 * time.Minute),
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = ft.s.AskPreparedCard(context.Background(), ix, approvalops.Operation{
				Durable: &d,
				Apply: func(context.Context, proto.Resolution) (string, error) {
					return "old", nil
				},
			})
		}()
		ft.waitPending(1)

		// Crash 10 seconds in (before the 75s detach timer fires).
		elapse(10 * time.Second)
		ft.s.fleet.mu.Lock()
		crashed := ft.s.fleet.interactions[ix.ID].prepared
		stopPreparedTimersLocked(crashed)
		close(crashed.Release) // release crashed process's goroutine cleanly inside synctest bubble without mutating store
		ft.s.fleet.mu.Unlock()
		<-done

		st := &restoreMem{fleetMem: ft.st}
		ext2 := &durableExtStub{}
		restarted := newRestartedService(t, Options{Hub: ft.f, Devices: ft.d, Store: func() Store { return st }, Logf: testLogf(t)})
		restarted.SetExtensions(ext2)
		restarted.restoreInteractions(context.Background())
		restarted.recoverApprovalJournals(context.Background())

		pending := restarted.pendingInteractions()
		if len(pending) != 1 || pending[0].ID != ix.ID {
			t.Fatalf("pre-detach restored pending = %+v", pending)
		}
		if left := time.Until(pending[0].ExpiresAt); left < 23*time.Hour+55*time.Minute {
			t.Fatalf("promoted remaining window = %v, want ~24h from creation", left)
		}
		allow := true
		if err := restarted.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatalf("confirm promoted card failed: %v", err)
		}
		if ext2.execCount.Load() != 1 {
			t.Fatalf("ext2 executions = %d, want 1", ext2.execCount.Load())
		}
		delivered := waitFakeApprovalResult(t, ft.f, ix.ID)
		if !strings.Contains(delivered, "Sent mail_move.") {
			t.Fatalf("delivered promoted result = %q", delivered)
		}
	})
}
