package a2ahop

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/quotaroute"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const a2aConfirmFor = 10 * time.Minute

func DeliveryMethod(method string) bool {
	return method == "session.a2a.send" || method == "session.a2a.wake"
}

func (s *Engine) A2ALoop(ctx context.Context) {
	ctx = db.Background(ctx) // the manager's own work: the background pool (#18578)
	backoff := relaypriority.NewIdleBackoff(time.Second, 15*time.Second)
	for backoff.Wait(ctx, s.a2aWake) {
		active := false
		if cfg := s.A2AConfig(ctx); cfg.Machines == nil || len(cfg.Machines) > 0 {
			if st, err := s.A2AStore(); err == nil {
				if rows, err := st.A2AClaim(ctx, 12); err != nil {
					s.logf("A2A delivery: %v", err)
				} else if active = len(rows) > 0; active {
					var workers sync.WaitGroup
					for _, r := range rows {
						workers.Go(func() {
							ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
							defer cancel()
							t, err := DecodeA2A(&r, nil)
							if err == nil {
								err = s.A2AProcess(ctx, st, cfg, t)
							}
							if err != nil && !errors.Is(err, errA2AConflict) && ctx.Err() == nil {
								s.logf("A2A %s: %v", r.ID, err)
							}
						})
					}
					workers.Wait()
				}
			}
		}
		backoff.Next(active)
	}
}

// A2ASignal kicks the delivery loop. A nil engine (a Service built as a literal
// in a unit test without New) is a no-op, matching the old nil wake channel's
// select/default behavior.
func (s *Engine) A2ASignal() {
	if s == nil || s.a2aWake == nil {
		return
	}
	select {
	case s.a2aWake <- struct{}{}:
	default:
	}
}

// Idle notifications shorten only the queued request's check lease. The
// delivery worker still uses the revision fence and the node's idle guard.
func (s *Engine) A2ARecipientIdle(ctx context.Context, ref a2aRef) {
	st, err := s.A2AStore()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := st.A2AReady(ctx, ref.Machine, ref.Session); err != nil {
		s.logf("A2A idle delivery: %v", err)
	}
	s.A2ASignal()
}

func DeliveryID(task string, seq int) string {
	return fmt.Sprintf("%s%s-%d", proto.A2ADeliveryPrefix, task, seq)
}

func (s *Engine) A2AItems(ctx context.Context, ref a2aRef) ([]proto.Item, error) {
	var res struct{ Items []proto.Item }
	err := s.call(ctx, ref.Machine, DeviceSessionItems, map[string]any{"session_id": ref.Session, "turns": 4, "lazy_images": true}, &res)
	return res.Items, err
}

// A queued request needs a live permit, including after worker restart.
// Fail only its task record. Never stop the receiving session.
func (s *Engine) CollabLease(ctx context.Context, t *a2aTask) bool {
	return !GroupOwner(t.Owner) || len(t.Events) > 0 && t.Events[0].ID == t.Request &&
		t.Source() == (a2aRef{}) && t.Launch == nil && !t.Interrupt && !t.OwnerAuthorized &&
		s.a2aWakes.groups.Live(ctx, t.Owner, t.ID, t.Request, t.Target(), t.Events[0].Text)
}

func (s *Engine) A2AProcess(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, t *a2aTask) error {
	if !relaypriority.A2ATerminal(t.State) && !s.CollabLease(ctx, t) {
		t.Fail("The collaboration turn is no longer authorized.", false)
		return s.A2ASave(ctx, st, t)
	}
	if t.SourceSession != "" && !s.A2ATaskEndpointAllowed(ctx, cfg, t.Source(), t) {
		if !relaypriority.A2ATerminal(t.State) && s.A2AEndpointClosed(ctx, cfg, t.Source()) {
			t.Fail("The sending session was closed.", false)
			return s.A2ASave(ctx, st, t)
		}
		return nil
	}
	if !s.A2ATaskEndpointAllowed(ctx, cfg, t.Target(), t) {
		if !t.TargetClosed && s.A2AEndpointClosed(ctx, cfg, t.Target()) {
			t.TargetClosed = true
			if !relaypriority.A2ATerminal(t.State) {
				t.Fail("The receiving session was closed.", true)
			}
			return s.A2ASave(ctx, st, t)
		}
		if !t.TargetClosed || !s.A2AMachineAllowed(ctx, cfg, t.TargetMachine) {
			return nil
		}
	}
	if t.State == a2aQueued {
		return s.A2AProcessQueued(ctx, st, cfg, t)
	}
	// If A2A subagent launches were disabled while a launch was still queued (never sent to a node),
	// fail it explicitly even before the target computer comes back online. Already-attempted launches
	// keep reconciling normally, and ordinary peer messages or dispatches are unaffected.
	if t.Launch != nil && t.Launch.Pending && !t.Launch.Dispatch && !relaypriority.A2ATerminal(t.State) &&
		len(t.Events) > 0 && t.Events[0].Delivery == a2aQueued && !cfg.LaunchAllowed() {
		t.Fail("Starting new A2A subagent sessions is disabled by configuration.", true)
		s.forgetA2ASubagent(t.ID)
		return s.A2ASave(ctx, st, t)
	}
	offline := s.A2ATargetMachineOffline(ctx, t.Target())
	if !relaypriority.A2ATerminal(t.State) && offline != t.Disconnected {
		t.Disconnected = offline
		if len(t.Events) < a2aMaxEvents/4 {
			e := a2aEvent{ID: randomHex(16), Kind: "connection", Text: "The receiving computer reconnected."}
			if offline {
				e.Text = "The receiving computer disconnected. The task will be checked when it returns."
			}
			t.Append(e)
		}
		if err := s.A2ASave(ctx, st, t); err != nil {
			return err
		}
	}
	if !offline && t.Launch != nil && t.Launch.Pending && !relaypriority.A2ATerminal(t.State) {
		return s.A2ALaunch(ctx, st, t)
	}
	for i, e := range t.Events {
		if !a2aActiveDelivery(e) {
			continue
		}
		// Start the bounded delivery wait only when the task is active, not
		// while it is behind another task in the recipient's FIFO.
		if e.Kind == "message" && e.Delivery == a2aQueued && e.WaitingSince.IsZero() {
			t.Events[i].WaitingSince = time.Now().UTC()
			if err := s.A2ASave(ctx, st, t); err != nil {
				return err
			}
		}
		to, from := t.Target(), t.Source()
		if offline && e.Kind == "message" {
			if e.Delivery == a2aQueued {
				if _, err := s.A2ASetWaitingReason(ctx, st, t, i, a2aComputerOfflineWaitingReason); err != nil {
					return err
				}
			}
			if changed, err := s.A2ACheckQueueAlert(ctx, st, cfg, t, false); changed || err != nil {
				return err
			}
			if changed, err := s.A2AExpireDelivery(ctx, st, t, i); changed || err != nil {
				return err
			}
			_, err := s.A2ADeliverPendingAlert(ctx, st, cfg, t)
			return err
		}
		if !offline && e.Kind == "message" && e.Delivery == a2aQueued && e.DeliveryReason == a2aComputerOfflineWaitingReason {
			if _, err := s.A2ASetWaitingReason(ctx, st, t, i, ""); err != nil {
				return err
			}
		}
		if e.Kind != "message" {
			to, from = from, to
		}
		changed, err := s.A2ADeliver(ctx, st, cfg, t, i, to, from)
		if err != nil || changed {
			return err
		}
		if e.Kind == "message" {
			_, err := s.A2ADeliverPendingAlert(ctx, st, cfg, t)
			return err
		}
	}
	if relaypriority.A2ATerminal(t.State) {
		if !slices.ContainsFunc(t.Events, a2aActiveDelivery) {
			return s.A2ASave(ctx, st, t)
		}
		return nil
	}
	if t.State == a2aInput && t.SourceSession != "" {
		return s.A2AObserveAnswer(ctx, st, t)
	}
	if offline {
		return nil
	}
	return s.A2AObserve(ctx, st, t)
}

func (s *Engine) A2AEndpointClosed(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef) bool {
	if !s.A2AMachineAllowed(ctx, cfg, ref.Machine) {
		return false
	}
	if _, deleted, _ := s.deletedConversation(ctx, ref.Machine, ref.Session); deleted {
		return true
	}
	if row, ok, _ := s.archivedRow(ctx, ref.Machine, ref.Session); ok && row.Archived {
		return true
	}
	row, ok, err := s.sessionNow(ctx, ref.Machine, ref.Session)
	return err == nil && ok && (row.Archived || row.IsDeleted() || row.HiddenByDirectory() || s.hiddenByDirectory(ref.Machine, row))
}

func (s *Engine) A2AExpireDelivery(ctx context.Context, st a2aStore, t *a2aTask, i int) (bool, error) {
	e := &t.Events[i]
	since := e.Attempted
	if e.Delivery == a2aQueued {
		if e.Kind != "message" {
			return false, nil
		}
		since = e.WaitingSince
	}
	if since.IsZero() || time.Since(since) < a2aConfirmFor {
		return false, nil
	}
	if e.Kind == "message" && !relaypriority.A2ATerminal(t.State) {
		reason := "Persona could not confirm delivery of the request."
		if e.Delivery == a2aQueued {
			reason = "The request could not be delivered within ten minutes of becoming active. " + a2aWaitingReason(*e)
		}
		t.Fail(reason, true)
	} else {
		e.Delivery = a2aExpired
	}
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return true, s.A2ASave(keep, st, t)
}

func (t *a2aTask) Fail(message string, wake bool) {
	for i := range t.Events {
		switch t.Events[i].Delivery {
		case a2aQueued:
			t.Events[i].Delivery = a2aDiscarded
		case a2aSending, a2aUncertain:
			t.Events[i].Delivery = a2aExpired
		}
	}
	if t.Launch != nil {
		t.Launch.Pending = false
	}
	e := a2aEvent{ID: randomHex(16), Kind: "status", State: a2aFailed, Text: message}
	if wake {
		e = Return(t, e)
	}
	t.Append(e)
}

// A text-only parent can answer the latest question in the turn that received
// it. The event ID makes recovery idempotent across Manager restarts.
func (s *Engine) A2AObserveAnswer(ctx context.Context, st a2aStore, t *a2aTask) error {
	idx := len(t.Events) - 1
	for idx >= 0 && t.Events[idx].State != a2aInput {
		idx--
	}
	if idx < 0 || t.Events[idx].Delivery != a2aDelivered {
		return nil
	}
	sess, ok, err := s.sessionNow(ctx, t.SourceMachine, t.SourceSession)
	if err != nil || !ok || !Idle(sess) {
		return nil
	}
	if sp := runSpace(sess); sp != "" && s.trackPolicy(ctx, sp).ConfirmOutbound {
		// A space whose hand-offs are confirmed answers with a2a_send and its task_id (a2aConfirm), never by this
		// unconfirmed pick-up of its reply.
		return nil
	}
	question := t.Events[idx]
	items, err := s.A2AItems(ctx, t.Source())
	if err != nil {
		return nil
	}
	answerText, ok := relaypriority.TurnAnswer(items, DeliveryID(t.ID, question.Seq))
	if !ok {
		return nil
	}
	answer, ok := relaypriority.ReplyBody(answerText, "A2A "+t.ID+" answer")
	if !ok || s.a2aCanSendMessage(ctx, t.Source(), t.Target(), answer) != nil {
		return nil
	}
	changed, err := Continue(t, fmt.Sprintf("persona-answer-%d", question.Seq), answer)
	if err != nil || !changed {
		return err
	}
	return s.A2ASave(ctx, st, t)
}

func (t *a2aTask) DiscardStaleQueueAlert() {
	if t.QueueAlertSeq <= 0 {
		return
	}
	if idx := EventIndex(t, t.QueueAlertSeq); idx >= 0 && t.Events[idx].Delivery == a2aQueued {
		t.Events[idx].Delivery = a2aDiscarded
	}
}

func (s *Engine) A2ADeliverPendingAlert(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, t *a2aTask) (bool, error) {
	idx := EventIndex(t, t.QueueAlertSeq)
	if idx < 0 || !a2aActiveDelivery(t.Events[idx]) || t.SourceSession == "" {
		return false, nil
	}
	return s.A2ADeliver(ctx, st, cfg, t, idx, t.Source(), t.Target())
}

func (s *Engine) A2ACheckQueueAlert(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, t *a2aTask, queuedBehindTask bool) (bool, error) {
	threshold := cfg.QueueAlertAfter()
	if threshold <= 0 || t.QueueAlerted || !t.Wake || t.SourceSession == "" || relaypriority.A2ATerminal(t.State) {
		return false, nil
	}
	idx := -1
	for i := len(t.Events) - 1; i >= 0; i-- {
		if t.Events[i].Kind == "message" {
			idx = i
			break
		}
	}
	if idx < 0 || t.Events[idx].Delivery != a2aQueued {
		return false, nil
	}
	msgEv := t.Events[idx]
	now := s.a2aWakes.clock()
	if !relaypriority.A2AAlertDue(t.Wake, t.SourceSession, t.QueueAlerted, msgEv.At, now, threshold) {
		return false, nil
	}
	label := t.TargetMachine + "/" + t.TargetSession
	if row, ok := s.A2ASessionRow(ctx, t.Target()); ok && strings.TrimSpace(row.Title) != "" {
		label = strings.TrimSpace(row.Title) + " (" + label + ")"
	}
	text := relaypriority.FormatA2AQueueAlert(s.lang(ctx), t.ID, label, now.Round(0).Sub(msgEv.At.Round(0)), msgEv.DeliveryReason, queuedBehindTask)
	t.QueueAlerted = true
	t.Append(a2aEvent{ID: "persona-queue-alert-" + t.ID, Kind: "progress", Text: text, Delivery: a2aQueued})
	t.QueueAlertSeq = t.Events[len(t.Events)-1].Seq
	if err := s.A2ASave(ctx, st, t); err != nil {
		return false, err
	}
	s.A2ASignal()
	return true, nil
}

func (s *Engine) A2AProcessQueued(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, t *a2aTask) error {
	if changed, err := s.A2ADeliverPendingAlert(ctx, st, cfg, t); changed || err != nil {
		return err
	}
	if alerted, err := s.A2ACheckQueueAlert(ctx, st, cfg, t, true); alerted || err != nil {
		return err
	}
	if !cfg.UrgentInterruptEnabled() || !t.Interrupt || !relaypriority.IsUrgent(t.Priority, t.OwnerAuthorized) || !t.PreemptedAt.IsZero() {
		return nil
	}
	if s.A2ATargetMachineOffline(ctx, t.Target()) {
		return nil
	}
	sess, ok, err := s.sessionNow(ctx, t.TargetMachine, t.TargetSession)
	if err != nil || !ok {
		return nil
	}
	sess = s.A2ADecorated(sess)
	rows, err := st.A2AList(ctx, "", t.TargetMachine, t.TargetSession, "", a2aWorking, "", true, nil, 5)
	if err != nil {
		return err
	}
	canPreempt := false
	for _, row := range rows {
		if row.ID == t.ID || row.State != a2aWorking {
			continue
		}
		if other, decErr := DecodeA2A(&row, nil); decErr == nil && other != nil && !relaypriority.IsUrgent(other.Priority, other.OwnerAuthorized) {
			canPreempt = true
			break
		}
	}
	if !canPreempt {
		return nil
	}
	if sess.Assistant && s.A2AOwnerTurnActive(t.TargetSession, s.a2aWakes.clock()) && !relaypriority.OwnerTurnPreemptAllowed(relaypriority.BoolPtrOn(s.settings(ctx).RelayNoInterruptOwnerTurn), true, t.OwnerAuthorized) {
		return nil
	}
	if err := s.call(ctx, t.TargetMachine, "session.interrupt", map[string]any{"session_id": t.TargetSession}, nil); err != nil {
		return err
	}
	t.PreemptedAt = s.a2aWakes.clock().UTC()
	if len(t.Events) > 0 && t.Events[0].Kind == "message" {
		t.Events[0].DeliveryReason = a2aTurnInterruptedWaitingReason
	}
	if err := s.A2ASave(ctx, st, t); err != nil {
		return err
	}
	s.A2ASignal()
	return nil
}

func (s *Engine) A2ADeliver(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, t *a2aTask, i int, to, from a2aRef) (bool, error) {
	e := &t.Events[i]
	id := DeliveryID(t.ID, e.Seq)
	// Seq gate (C): defer a queued event while an earlier same-task event is queued/sending, keeping receipts ordered.
	// Exempt the one-shot sender-side queue-wait alert, which intentionally fires while the original message is still queued.
	if e.Delivery == a2aQueued && e.Seq != t.QueueAlertSeq && EarlierDeliveryPending(t, i) {
		return false, nil
	}
	if e.Delivery != a2aQueued {
		if items, err := s.A2AItems(ctx, to); err == nil && relaypriority.TurnEcho(items, id) {
			return true, s.A2AReceipt(ctx, st, t.ID, e.Seq, a2aDelivered)
		}
		var status proto.SessionEchoStatus
		if err := s.call(ctx, to.Machine, proto.MethodSessionEchoStatus, map[string]string{"session_id": to.Session, "client_msg_id": id}, &status); err == nil {
			if status.State == proto.EchoSeen {
				return true, s.A2AReceipt(ctx, st, t.ID, e.Seq, a2aDelivered)
			}
		}
		if changed, err := s.A2AExpireDelivery(ctx, st, t, i); changed || err != nil {
			return changed, err
		}
		if e.Delivery == a2aSending && !s.a2aWakes.isInFlight(to) && time.Since(e.Attempted) > 15*time.Second {
			return true, s.A2AReceipt(ctx, st, t.ID, e.Seq, a2aUncertain)
		}
		return false, nil
	}
	deferOrExpire := func() (bool, error) {
		if e.Kind == "message" && e.Delivery == a2aQueued {
			if alerted, alertErr := s.A2ACheckQueueAlert(ctx, st, cfg, t, false); alerted || alertErr != nil {
				return alerted, alertErr
			}
		}
		return s.A2AExpireDelivery(ctx, st, t, i)
	}
	sess, ok, err := s.sessionNow(ctx, to.Machine, to.Session)
	if err == nil && ok && e.Kind != "message" && relaypriority.ClearUnlistedWait(&e.WaitingSince) {
		return true, s.A2ASave(ctx, st, t)
	}
	if err != nil || !ok {
		if errors.Is(err, apierr.ErrOffline) {
			if _, setErr := s.A2ASetWaitingReason(ctx, st, t, i, a2aComputerOfflineWaitingReason); setErr != nil {
				return false, setErr
			}
		} else if err == nil && !ok && e.Kind != "message" && s.probeUnlistedSession(ctx, to.Machine, to.Session, false).absent {
			started, expired := relaypriority.NoteUnlistedWait(&e.WaitingSince, time.Now(), a2aConfirmFor)
			if expired {
				e.Delivery = a2aExpired
			}
			if started || expired {
				return true, s.A2ASave(ctx, st, t)
			}
		}
		return deferOrExpire()
	}
	sess = s.A2ADecorated(sess) // the node's row: the hub's Assistant flag, which a2aTaskSendable and ResumeAllowed read
	now := s.a2aWakes.clock()
	urgent := relaypriority.IsUrgent(t.Priority, t.OwnerAuthorized)
	allowBusy, canInterrupt := relaypriority.A2ABusyEligible(e.Kind == "message", cfg.PriorityQueueEnabled(), cfg.UrgentInterruptEnabled(), t.Interrupt, urgent, sess.Assistant, sess.Agent, sess.Status, sess.Starting)
	if sess.Assistant && s.A2AOwnerTurnActive(to.Session, now) && !(canInterrupt && relaypriority.OwnerTurnPreemptAllowed(relaypriority.BoolPtrOn(s.settings(ctx).RelayNoInterruptOwnerTurn), true, t.OwnerAuthorized)) {
		s.A2AHoldInTurn(ctx, t, i, to, from, sess) // the parent sees a child's report at its next tool call (a2a_inturn.go)
		if _, err := s.A2ASetWaitingReason(ctx, st, t, i, a2aOwnerTurnWaitingReason); err != nil {
			return false, err
		}
		return deferOrExpire()
	}
	allowSubagent := t.Launch != nil && t.Target() == to
	assistantWake := a2aAssistantWakeAllowed(sess, t, to)
	resume := !assistantWake && e.Kind != "message" && ResumeAllowed(sess, allowSubagent)
	if !assistantWake && !resume && (!a2aTaskSendable(sess, t, to) || (!Idle(sess) && !allowBusy)) {
		s.A2AHoldInTurn(ctx, t, i, to, from, sess)
		if reason := a2aCannotDeliverReason(sess, e.Kind == "message"); reason != "" {
			if _, err := s.A2ASetWaitingReason(ctx, st, t, i, reason); err != nil {
				return false, err
			}
		} else if a2aIsManagedWaitingReason(e.DeliveryReason) && e.DeliveryReason != "" {
			if _, err := s.A2ASetWaitingReason(ctx, st, t, i, ""); err != nil {
				return false, err
			}
		}
		return deferOrExpire()
	}
	if device, remote := strings.CutPrefix(t.Owner, "device:"); remote && e.Kind == "message" {
		revoked, err := s.credentialRevoked(ctx, device)
		if err != nil {
			return false, err
		}
		if revoked {
			e.Delivery = a2aDiscarded
			t.Append(a2aEvent{ID: randomHex(16), Kind: "status", State: a2aCanceled})
			return true, s.A2ASave(ctx, st, t)
		}
	}
	execMachine := s.logicalExecutionMachine(ctx, to.Machine, to.Session)
	body, err := s.BudgetA2AReceipt(ctx, t, e, to, from)
	if err != nil {
		return false, err
	}
	event := *e
	event.Text = body
	text := Prompt(t, &event, from, string(s.lang(ctx)), s.A2ASessionExecutable(ctx, execMachine, sess))
	if assistantWake {
		senderKey := a2aWakeSenderKey(t, e.Kind == "message")
		proceed, waitReason := s.a2aWakes.begin(to, senderKey, now)
		if !proceed {
			s.A2AHoldInTurn(ctx, t, i, to, from, sess) // it goes with the wake in flight's next one, or a tool call (M3)
			if waitReason != "" {
				if _, err := s.A2ASetWaitingReason(ctx, st, t, i, waitReason); err != nil {
					return false, err
				}
			}
			return deferOrExpire()
		}
		_, params := relaypriority.A2AParams(to.Session, text, id, t.MessageSource(from), true, true)
		if t.ContentTaint.Active() {
			params[proto.ParamContentTaint] = t.ContentTaint.Clone()
		}
		s.putConversationCategories(ctx, to.Machine, to.Session, params)
		if err := s.A2AAssistantWakeModel(ctx, to.Machine, to.Session, params); err != nil {
			s.a2aWakes.finish(to, senderKey, now, true, a2aWakeModelWaitingReason)
			if _, setErr := s.A2ASetWaitingReason(ctx, st, t, i, a2aWakeModelWaitingReason); setErr != nil {
				return false, setErr
			}
			return deferOrExpire()
		}
		e.Delivery, e.Attempted, e.DeliveryReason = a2aSending, time.Now().UTC(), ""
		if err := s.A2ASave(ctx, st, t); err != nil {
			s.a2aWakes.abort(to, senderKey, now)
			return false, err
		}
		var more string
		var wakeClaim wakeInTurnClaim
		if !GroupOwner(t.Owner) {
			more, wakeClaim = s.TakeInTurnForWake(ctx, st, to.Session)
		}
		if more != "" {
			params["text"] = text + "\n\n" + more // M3: what else is kept for it goes in this one wake
		}
		taskID, seq, wakeAt := t.ID, e.Seq, now
		go func() {
			wakeCtx, cancel := context.WithTimeout(s.runCtx(), agentStartTimeout)
			defer cancel()
			if !s.CollabLease(wakeCtx, t) {
				s.a2aWakes.abort(to, senderKey, now)
				s.A2ASignal()
				return
			}
			receipt, reason, noDelivery, sendErr := s.A2ASendNodeWithOutcome(wakeCtx, st, taskID, seq, to, "session.a2a.send", params, true)
			if !wakeClaim.Empty() {
				keep, keepCancel := context.WithTimeout(context.WithoutCancel(wakeCtx), 3*time.Second)
				s.FinishWakeInTurn(keep, st, wakeClaim, receipt, reason, noDelivery)
				s.SignalInTurn(keep, to.Machine, to.Session)
				keepCancel()
			}
			s.a2aWakes.finish(to, senderKey, wakeAt, noDelivery, reason)
			if sendErr != nil {
				s.logf("A2A wake assistant %s: %v", taskID, sendErr)
			}
			s.A2ASignal()
		}()
		return true, nil
	}
	e.Delivery, e.Attempted = a2aSending, time.Now().UTC()
	if a2aIsManagedWaitingReason(e.DeliveryReason) {
		e.DeliveryReason = ""
	}
	if err := s.A2ASave(ctx, st, t); err != nil {
		return false, err
	}
	method, params := relaypriority.A2AParams(to.Session, text, id, t.MessageSource(from), resume, sess.Capabilities != nil && sess.Capabilities.A2AWakeOnSend)
	if t.ContentTaint.Active() {
		params[proto.ParamContentTaint] = t.ContentTaint.Clone()
	}
	if e.Kind == "message" && urgent && (cfg.PriorityQueueEnabled() || cfg.UrgentInterruptEnabled()) {
		params["a2a_priority"] = cmp.Or(t.Priority, relaypriority.Urgent)
	}
	if canInterrupt && sess.Assistant && s.A2AOwnerTurnActive(to.Session, s.a2aWakes.clock()) && !relaypriority.OwnerTurnPreemptAllowed(relaypriority.BoolPtrOn(s.settings(ctx).RelayNoInterruptOwnerTurn), true, t.OwnerAuthorized) {
		canInterrupt = false
	}
	if canInterrupt {
		params["a2a_interrupt"] = true
		params["interject_background"] = true
	}
	if method == "session.a2a.wake" {
		taskID, seq := t.ID, e.Seq
		go func() {
			ctx, cancel := context.WithTimeout(s.runCtx(), agentStartTimeout)
			defer cancel()
			if err := s.A2ASendNode(ctx, st, taskID, seq, to, method, params); err != nil {
				s.logf("A2A wake %s: %v", taskID, err)
			}
			s.A2ASignal()
		}()
		return true, nil
	}
	if !s.CollabLease(ctx, t) {
		t.Fail("The collaboration turn is no longer authorized.", false)
		return true, s.A2ASave(ctx, st, t)
	}
	return true, s.A2ASendNode(ctx, st, t.ID, e.Seq, to, method, params)
}

func ResumeAllowed(sess proto.Session, allowSubagent bool) bool {
	return relaypriority.A2AResumeAllowed(sess, allowSubagent)
}

func (s *Engine) A2ASendNode(ctx context.Context, st a2aStore, taskID string, seq int, to a2aRef, method string, params map[string]any) error {
	_, _, _, err := s.A2ASendNodeWithOutcome(ctx, st, taskID, seq, to, method, params, false)
	return err
}

func (s *Engine) A2ASendNodeWithOutcome(ctx context.Context, st a2aStore, taskID string, seq int, to a2aRef, method string, params map[string]any, assistantWake bool) (receipt, reason string, noDelivery bool, err error) {
	var out relaypriority.A2AReply
	callErr := s.call(ctx, to.Machine, method, params, &out)
	receipt, reason = out.Receipt(method, to.Session, callErr, assistantWake)
	if assistantWake && reason == relaypriority.NodeBusyWaitingReason && s.A2AOwnerTurnActive(to.Session, s.a2aWakes.clock()) {
		reason = a2aOwnerTurnWaitingReason
	}
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return receipt, reason, receipt == a2aQueued, s.A2AReceipt(keep, st, taskID, seq, receipt, reason)
}

func MessageSource(from a2aRef) *proto.MessageSource {
	return relaypriority.A2AMessageSource(from.Machine, from.Session)
}

func (t *a2aTask) MessageSource(from a2aRef) *proto.MessageSource {
	if GroupOwner(t.Owner) {
		return GroupSource(t.Owner)
	}
	return MessageSource(from)
}

func Prompt(t *a2aTask, e *a2aEvent, from a2aRef, language, executable string) string {
	source := t.MessageSource(from)
	state := e.State
	if state == "" {
		state = t.State
	}
	urgent := e.Kind == "message" && relaypriority.IsUrgent(t.Priority, t.OwnerAuthorized) && (t.PriorityQueue || t.UrgentInterrupt)
	text := prompts.RenderA2AMessage(prompts.A2AMessage{ID: t.ID, Sender: source.Title, State: state,
		Request: e.Kind == "message", Urgent: urgent, Text: e.Text, Language: language, Executable: executable})
	return prompts.RelayMessageText(text, source, DeliveryID(t.ID, e.Seq))
}

func (s *Engine) BudgetA2AReceipt(ctx context.Context, t *a2aTask, e *a2aEvent, to, from a2aRef) (string, error) {
	// Requests can carry the owner's own text. A question must go out with
	// every option visible to its recipient on the first turn.
	state := firstNonEmpty(e.State, t.State)
	if e.Kind == "message" || state == a2aInput || state == a2aAuth {
		return e.Text, nil
	}
	budget := eventA2ABytes
	if e.Kind == "progress" {
		budget = eventFYIBytes
	}
	if len(e.Text) <= budget {
		return e.Text, nil
	}
	if !s.relayCanExpandEvent(ctx, to.Machine, to.Session) {
		return textfmt.ClipBytes(e.Text, budget), nil
	}
	return s.budgetSystemEvent(ctx, to.Machine, to.Session, systemEvent{
		budget: budget, key: DeliveryID(t.ID, e.Seq), title: "A2A task " + t.ID, source: MessageSource(from).Title,
		status: firstNonEmpty(e.State, e.Kind), payload: e.Text,
	})
}

// a2aSessionExecutable returns the recipient node's JSON-encoded executable when sess calls Persona's tools from a
// terminal the node can verify (a pane or a Codex thread) and has no Persona MCP tools, using task handoff's
// classification (#9846, #13893). Assistant sessions, Persona MCP integrations, and runtimes stay empty.
func (s *Engine) A2ASessionExecutable(ctx context.Context, machine string, sess proto.Session) string {
	if sess.Assistant {
		return ""
	}
	entry := s.adoptedTaskEntry(ctx, machine, sess)
	if !entry.Terminal() {
		return ""
	}
	return entry.Executable
}

// a2aLaunchExecutable returns the target node's JSON-encoded executable for the first prompt of an Agent launched by
// A2A or dispatch_start, unless the launch runs on a runtime or its launcher is known to run Claude Code (which Persona
// starts with its MCP tools) (#13893).
func (s *Engine) A2ALaunchExecutable(ctx context.Context, dev Device, params map[string]any) string {
	asked, _ := params["host"].(string)
	if models.AgentStartHost(dev, asked) != "" {
		return ""
	}
	launcher, _ := params["launcher"].(string)
	launcher = strings.TrimSpace(launcher)
	if launcher == "" || launcher == "claude" || proto.IsExternalLauncher(launcher) {
		return ""
	}
	if m, ok := s.models().ManagedNamed(ctx, launcher); ok {
		if m.AgentType() == "claude" || m.AgentType() == "agy" {
			return ""
		}
		return s.nodeExecutable(ctx, dev.ID)
	}
	if fit, ok := s.A2ALaunchAgent(ctx, dev.ID, launcher); ok {
		if !models.IsTerminalLauncherSource(fit.Source, fit.Agent) || fit.Agent == "claude" {
			return ""
		}
		return s.nodeExecutable(ctx, dev.ID)
	}
	if relaypriority.A2AKnownRuntimeLauncher(launcher) {
		return ""
	}
	return s.nodeExecutable(ctx, dev.ID)
}

func (s *Engine) A2ALaunchAgent(ctx context.Context, machine, launcher string) (models.StartAgent, bool) {
	normalize := func(fit models.StartAgent) models.StartAgent {
		if fit.Snapshot == "" && fit.Agent == "claude" && (proto.IsWorkAgentType(launcher) || proto.IsNoModeAgentType(launcher)) {
			fit.Agent = launcher
		}
		return fit
	}
	lctx, cancel := context.WithTimeout(models.WithUnhidden(ctx, launcher), min(s.agentStartListTimeout(), time.Second))
	defer cancel()
	if list, known := s.models().LaunchersHere(lctx, machine); known {
		discovered := make([]ConfiguredLauncher, 0, len(list))
		for _, l := range list {
			discovered = append(discovered, ConfiguredLauncher{Launcher: l})
		}
		overrides := s.hello(ctx).Models.Launchers[machine]
		if fit := models.ConfiguredStartAgentLookup(discovered, overrides)(launcher); fit != (models.StartAgent{}) {
			return normalize(fit), true
		}
	}
	if fit := s.models().LastSeenAgent(ctx, machine, launcher); fit != (models.StartAgent{}) {
		return normalize(fit), true
	}
	if l, ok := s.models().ConfiguredLauncher(ctx, machine, launcher); ok && l.Source != proto.ExternalLauncherSource {
		fit := models.LauncherStartAgent(l)
		if fit.Agent == "" {
			fit.Agent = cmp.Or(l.Agent, "claude")
			if l.Agent == "" && (launcher == "codex" || proto.IsWorkAgentType(launcher) || proto.IsNoModeAgentType(launcher)) {
				fit.Agent = launcher
			}
		}
		return fit, true
	}
	return models.StartAgent{}, false
}

// Reserve a launch before handing it to a node. An ambiguous startup stays
// discoverable by its reserved session ID and is never started a second time.
func (s *Engine) A2ALaunch(ctx context.Context, st a2aStore, t *a2aTask) error {
	e := &t.Events[0]
	if e.Delivery != a2aQueued {
		if e.Delivery == a2aSending && time.Since(e.Attempted) <= agentStartTimeout {
			return nil
		}
		if sess, ok, _ := s.sessionNow(ctx, t.TargetMachine, t.TargetSession); ok {
			return s.A2ALaunched(ctx, st, t, sess, sess.StartError != "", sess.StartError)
		}
		if time.Since(e.Attempted) > agentStartTimeout+time.Minute {
			return s.A2ALaunched(ctx, st, t, proto.Session{}, true, "") // no answer and no session: unknown
		}
		return nil
	}
	if !t.Launch.Dispatch && !s.A2AConfig(ctx).LaunchAllowed() {
		t.Fail("Starting new A2A subagent sessions is disabled by configuration.", true)
		s.forgetA2ASubagent(t.ID)
		return s.A2ASave(ctx, st, t)
	}
	dev, ok := s.machineByName(ctx, t.TargetMachine)
	if !ok || !dev.Online && !dev.Reachable {
		return nil
	}
	dev.ID = cmp.Or(dev.ID, t.TargetMachine)
	e.Delivery, e.Attempted = a2aSending, time.Now().UTC()
	if err := s.A2ASave(ctx, st, t); err != nil {
		return err
	}
	taskID, mid, sid := t.ID, t.TargetMachine, t.TargetSession
	permMode := cmp.Or(t.Launch.PermissionMode, "plan")
	taskSnap := a2aTask{A2ARow: db.A2ARow{ID: t.ID, State: t.State}}
	first := *e
	from := t.Source()
	lang := string(s.lang(ctx))
	launchCopy := *t.Launch
	request := map[string]any{"cwd": launchCopy.CWD, "session_id": sid,
		"client_msg_id":  DeliveryID(taskID, 1),
		"message_source": MessageSource(from)}
	taintCopy := t.ContentTaint.Clone()
	if taintCopy.Active() {
		taintCopy.SessionScoped = true
		request[proto.ParamContentTaint] = taintCopy
	}
	go func() {
		ctx, cancel := context.WithTimeout(s.runCtx(), agentStartTimeout)
		defer cancel()
		var resolved assistantwire.ResolvedLaunchWire
		var err error
		if launchCopy.Resolved != nil {
			resolved = *launchCopy.Resolved
			if block := s.models().ResolvedGuardrailBlock(models.WithGuardrailWorkload(ctx, quotaroute.WorkloadSubagentBatch), resolved); block != nil {
				err = errors.New(block.QuotaNote)
			}
		} else {
			ceiling, ceilingSource := launchCopy.CallerCeiling, launchCopy.CallerCeilingSource
			if ceiling == "" {
				ceiling, ceilingSource = s.callerCapabilityCeiling(ctx, from.Machine, from.Session)
			}
			resolved, _, err = s.models().ResolveLaunch(ctx, models.LaunchResolveReq{
				Draft: assistantwire.LaunchDraftInput{
					Machine: mid, Workdir: launchCopy.CWD, Branch: launchCopy.Branch, Preset: launchCopy.Tier,
					Runtime: launchCopy.Runtime, Channel: launchCopy.Channel, Launcher: launchCopy.Launcher, Model: launchCopy.Model,
					Effort: launchCopy.Effort, Speed: launchCopy.Speed, Capability: launchCopy.Capability, LegacyPermissionMode: permMode,
				},
				DraftFn: launchadapt.DraftFromA2ASend, EntryPoint: "a2a_send", Target: &dev,
				IgnorePresetPermission: true, AllowUnlistedExplicitLauncher: true, AllowManagedAgyReadonly: true, FailClosedReadonly: true,
				Caller: assistantwire.LaunchCallerInput{Ceiling: ceiling, CeilingSource: ceilingSource, ParentMachine: from.Machine, ParentSession: from.Session, Outbound: "allowed"},
			})
		}
		var started proto.Session
		definite := err != nil
		if err == nil {
			s.models().ApplyResolvedToParams(ctx, resolved, request)
			request["prompt"] = Prompt(&taskSnap, &first, from, lang, s.A2ALaunchExecutable(ctx, dev, request))
			started, err = s.startResolved(assistantwire.WithPlacementTask(ctx, taskID), resolved, request, launchCustodyMeta{
				ParentMachine: from.Machine, ParentSession: from.Session, Origin: proto.SubagentOriginA2A, A2ATaskID: taskID,
			})
			if err == nil && started.SessionID != "" && taintCopy.Active() {
				if tp, ok := s.d.(contentTaintPropagator); ok {
					tp.RecordSessionContentTaint(cmp.Or(started.MachineID, mid), started.SessionID, taintCopy)
				}
			}
			definite = err != nil && !s.startResultUnknown(err) && !s.sendUnknown(err)
		}
		keep, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		if started.SessionID == "" && !definite {
			_ = s.A2AReceipt(keep, st, taskID, 1, a2aUncertain)
			return
		}
		why := ""
		if definite {
			why = err.Error()
		}
		t, readErr := DecodeA2A(st.A2AGet(keep, taskID))
		if readErr == nil && t != nil && t.Launch.Pending && !relaypriority.A2ATerminal(t.State) {
			if err := s.A2ALaunched(keep, st, t, started, definite, why); err != nil {
				s.logf("A2A launch %s: %v", taskID, err)
			}
		}
		s.A2ASignal()
	}()
	return nil
}

// a2aLaunched records how t's launch ended: session started, or the launch failed. why is what a definite failure
// gives as its reason (relaypriority.NotStarted), "" for a start whose outcome is unknown.
func (s *Engine) A2ALaunched(ctx context.Context, st a2aStore, t *a2aTask, session proto.Session, failed bool, why string) error {
	previous := t.TargetSession
	t.Launch.Pending = false
	if failed {
		if len(t.Events) > 0 {
			t.Events[0].Delivery = a2aDiscarded
		}
		t.Append(Return(t, a2aEvent{ID: randomHex(16), Kind: "status", State: a2aFailed, Text: relaypriority.NotStarted(why)}))
	} else {
		t.TargetSession = session.SessionID
		if t.Launch.Branch != "" {
			t.Launch.Worktree = session.Cwd
		}
		// The first prompt may still be queued. Observe its exact message
		// before treating the child as running.
		if len(t.Events) > 0 && t.Events[0].Delivery != a2aDelivered {
			t.Events[0].Delivery = a2aUncertain
		}
	}
	if err := s.A2ASave(ctx, st, t); err != nil {
		return err
	}
	if failed {
		s.forgetA2ASubagent(t.ID)
	} else if t.TargetSession != "" {
		s.recordA2ASubagent(t)
		if r := t.Launch.Resolved; previous != t.TargetSession && r != nil && r.DelegatedReadScopes != nil {
			s.notifyMCPChanges()
		}
		if s.fleetOn() {
			go s.publishSessions(t.TargetMachine)
		}
	}
	return nil
}

func NoDelivery(err error) bool { return callerror.A2ANoDelivery(err) }

func Idle(sess proto.Session) bool { return relaypriority.A2AIdle(sess) }

func EventIndex(t *a2aTask, seq int) int {
	if t == nil {
		return -1
	}
	return relaypriority.EventIndex(t.Events, seq)
}

func (s *Engine) A2AReceipt(ctx context.Context, st a2aStore, id string, seq int, receipt string, reasons ...string) error {
	for range 5 {
		t, err := DecodeA2A(st.A2AGet(ctx, id))
		if err != nil || t == nil {
			return err
		}
		idx := EventIndex(t, seq)
		if idx < 0 {
			return nil
		}
		e := &t.Events[idx]
		if !a2aActiveDelivery(*e) || e.Delivery == receipt {
			return nil
		}
		e.Delivery = receipt
		if receipt == a2aQueued && a2aReportSuperseded(t, idx) {
			e.Delivery, e.DeliveryReason = a2aDiscarded, ""
		} else if len(reasons) != 0 {
			e.DeliveryReason = reasons[0]
		}
		if e.Delivery == a2aQueued {
			if changed, err := s.A2AExpireDelivery(ctx, st, t, idx); changed || err != nil {
				if errors.Is(err, errA2AConflict) {
					continue
				}
				return err
			}
		}
		if receipt == a2aDelivered && e.Kind == "message" {
			t.DiscardStaleQueueAlert()
			if t.State == a2aSubmitted {
				t.Append(a2aEvent{ID: randomHex(16), Kind: "status", State: a2aWorking})
			}
		}
		if err := s.A2ASave(ctx, st, t); !errors.Is(err, errA2AConflict) {
			if err == nil && receipt == a2aDelivered {
				s.A2ARecordDeliveredHop(ctx, t, *e)
			}
			return err
		}
	}
	return errA2AConflict
}

type a2aInteractionRecorder interface {
	InteractionRecord(context.Context, string) (*db.InteractionRecord, error)
}

func a2aTrackedAuthPending(ctx context.Context, st a2aStore, t *a2aTask, cards []proto.Interaction, sess proto.Session) bool {
	if len(t.AuthInteractions) == 0 {
		// No card record was available at auth entry; follow the session's aggregate pending state conservatively.
		return relaypriority.PendingInteraction(sess.Status, sess.State, sess.PendingInteractions)
	}
	if relaypriority.AuthCardsPending(t.AuthInteractions, cards) {
		return true
	}
	recorder, ok := st.(a2aInteractionRecorder)
	if !ok {
		return false
	}
	for _, id := range t.AuthInteractions {
		rec, err := recorder.InteractionRecord(ctx, id)
		if err != nil {
			// A database read failure is not evidence that the owner's card ended.
			return true
		}
		if rec != nil && rec.Status == "pending" {
			return true
		}
	}
	return false
}

func (s *Engine) A2AObserve(ctx context.Context, st a2aStore, t *a2aTask) error {
	if t.State != a2aWorking && t.State != a2aAuth {
		return nil
	}
	idx := len(t.Events) - 1
	for idx >= 0 && t.Events[idx].Kind != "message" {
		idx--
	}
	if idx < 0 {
		return nil
	}
	message := t.Events[idx]
	sess, ok, err := s.sessionNow(ctx, t.TargetMachine, t.TargetSession)
	if err != nil || !ok {
		return nil
	}
	items, err := s.A2AItems(ctx, t.Target())
	if err != nil {
		return nil
	}
	cards := s.pendingInteractionsForSession(t.TargetMachine, t.TargetSession)
	trackedPending := t.State == a2aAuth && a2aTrackedAuthPending(ctx, st, t, cards, sess)
	state, text, stale, clearAt, persist := relaypriority.ObserveTask(
		t.State, t.ID, DeliveryID(t.ID, message.Seq), items, sess, message.Attempted,
		len(t.Events) >= a2aMaxEvents-1, t.AuthStale, t.AuthClearAt, trackedPending, t.AuthInteractions, a2aConfirmFor)
	t.AuthStale, t.AuthClearAt = stale, clearAt
	captureCards := relaypriority.ShouldCaptureAuthCards(t.State, state, t.AuthCardsCaptured)
	if captureCards {
		// Capture only this auth episode's entry observation. Cards raised by a later unrelated turn must not become
		// candidates whose approval result can complete or fail this task.
		t.AuthInteractions = relaypriority.AuthCardIDs(items, DeliveryID(t.ID, message.Seq), cards)
		t.AuthCardsCaptured = true
	}
	if state != "" && state != a2aWorking && state != a2aAuth {
		t.AuthInteractions, t.AuthCardsCaptured = nil, false
	}
	if state == "" {
		if persist || captureCards {
			return s.A2ASave(ctx, st, t)
		}
		return nil
	}
	t.Append(Return(t, a2aEvent{ID: randomHex(16), Kind: "status", State: state, Text: text}))
	return s.A2ASave(ctx, st, t)
}

func a2aWaitingReason(e a2aEvent) string { return relaypriority.WaitingReason(e.DeliveryReason) }
