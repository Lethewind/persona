package extmgr

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/collabport"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Monotone receipt cursor within one authorization. A second table always has a
// fresh ID, even when it uses the same group and root.
const (
	collabLarkStarted  = 1
	collabLarkFeedback = 2
	collabLarkFinished = 3
)

// Never hold the state lock over the engine or Feishu. Every write uses the
// latest snapshot and checks the grant, so a delayed receipt cannot revive it.
func (h *Manager) collabLarkUpdate(ctx context.Context, b collabLarkBinding, update func(*collabLarkBinding) bool) bool {
	l := &h.collabLark
	l.mu.Lock()
	defer l.mu.Unlock()
	next := l.state
	if !next.Enabled || b.ID == "" || b.RunID == "" {
		return false
	}
	i := slices.IndexFunc(next.Bindings, func(x collabLarkBinding) bool {
		return x.ID == b.ID && x.RunID == b.RunID && x.Pair == b.Pair && x.GroupID == b.GroupID && x.ChatID == b.ChatID && x.RootID == b.RootID && x.Mode == b.Mode
	})
	if i < 0 {
		return false
	}
	next.Bindings = slices.Clone(next.Bindings)
	if !update(&next.Bindings[i]) {
		return false
	}
	if err := h.collabLarkSaveLocked(ctx, next); err != nil {
		h.logf("collab: saving a Feishu receipt: %v", err)
		return false
	}
	return true
}

// Posts are always a reply to the approved root. Persist the outstanding write
// before leaving the hub. An ambiguous outcome is visible and never replayed.
func (h *Manager) collabLarkPost(b collabLarkBinding, purpose, text string) bool {
	return h.collabLarkCommitPost(b, purpose, text, nil)
}

// Persist the permission consumption and the unresolved delivery together.
// A crash before or during the external call leaves one visible uncertainty.
func (h *Manager) collabLarkCommitPost(b collabLarkBinding, purpose, text string, claim func(*collabLarkBinding) bool) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if b.RootID == "" || text == "" || !h.collabLarkUpdate(ctx, b, func(x *collabLarkBinding) bool {
		if claim != nil && !claim(x) {
			return false
		}
		x.Outstanding++
		return true
	}) {
		return false
	}
	api := h.collabLarkClient(ctx, b.Pair, b.ChatID)
	current, ok := h.collabLarkBindingFor(b.ChatID, b.RootID, b.Mode)
	if api == nil || !ok || current.ID != b.ID {
		return false
	}
	key := feishuReplyUUIDIn(b.RootID, "c", b.ID+":"+purpose, b.inThread())
	if id, err := api.Reply(ctx, b.RootID, botcard.TypeText, botcard.TextContent(text), key, b.inThread()); err != nil || strings.TrimSpace(id) == "" {
		h.logf("collab: Feishu reply for group %s was not confirmed: %v", b.GroupID, err)
		return false
	}
	return h.collabLarkUpdate(ctx, b, func(x *collabLarkBinding) bool { x.Outstanding--; return true })
}

// Only the latest eligible chair message can be reviewed. Each preview pins the
// exact text, revision, source and destination. An edit invalidates a stale click.
func (h *Manager) collabLarkPreview(ctx context.Context, b collabLarkBinding) *collabLarkSummaryPreview {
	if b.Candidate == "" {
		return nil
	}
	eng, _, _, err := h.collabEngine(ctx)
	if err != nil {
		return nil
	}
	m, err := eng.Message(ctx, b.GroupID, b.Candidate)
	if err != nil || !collabLarkChair(ctx, eng, b, m) {
		return nil
	}
	body := strings.TrimSpace(m.Text)
	if body == "" {
		return nil
	}
	if r := []rune(body); len(r) > collabLarkMaxRunes {
		body = string(r[:collabLarkMaxRunes]) + "…"
	}
	text := "[" + m.SenderName + "] " + body
	id := collabLarkDigest([]string{b.ID, b.ChatID, b.RootID, string(b.RunID), string(m.ID), strconv.Itoa(m.Revision), text})
	if id == "" {
		return nil
	}
	return &collabLarkSummaryPreview{ID: id, Text: text}
}

func collabLarkChair(ctx context.Context, eng collabport.Engine, b collabLarkBinding, m collabwire.GroupMessage) bool {
	if m.Kind != collabwire.GroupMessageKindChairSummary || m.GroupID != b.GroupID || m.RunID != b.RunID ||
		m.SenderID == collabOwnerID || m.SenderKind == collabwire.ParticipantKindHuman || m.ReturnedAfterTakeover {
		return false
	}
	run, err := eng.GetRun(ctx, b.RunID)
	return err == nil && run.GroupID == b.GroupID && run.Policy.ChairID == m.SenderID
}

// Event details, error messages, statements, links and evidence never become
// outbound text. The same listener observes normal execution and cancellation.
func (h *Manager) collabLarkEvent(ev collabwire.CollabEvent) {
	if ev.GroupID == "" || ev.RunID == "" {
		return
	}
	var out collabLarkOut
	switch ev.Kind {
	case collabwire.CollabEventKindPhaseChanged:
		switch ev.Detail {
		case string(collabwire.RoundtablePhaseConfirmed):
			out.status = collabLarkStarted
		case string(collabwire.RoundtablePhaseFeedbackWindow):
			out.status = collabLarkFeedback
		default:
			return
		}
	case collabwire.CollabEventKindMessageAppended:
		if ev.MessageID == "" {
			return
		}
		out.message = ev.MessageID
	case collabwire.CollabEventKindOwnerTakeover, collabwire.CollabEventKindRunStopped:
		out.status = collabLarkFinished
	default:
		return
	}
	st, err := h.collabLarkLoad(context.Background())
	if err != nil || !st.Enabled {
		return
	}
	for _, b := range st.Bindings {
		if b.GroupID == ev.GroupID && b.owns(ev.RunID) {
			if ev.RunID == b.FollowupID {
				if out.status != collabLarkFinished || b.FollowupDone {
					return
				}
				out.followup = ev.RunID
			}
			out.binding = b
			h.collabLarkQueueOut(out)
			return
		}
	}
}

func (h *Manager) collabLarkQueueOut(out collabLarkOut) {
	l := &h.collabLark
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.busy == 0 {
		l.queue = make(chan collabLarkOut, collabLarkQueue)
		go h.collabLarkWorker(l.queue)
	}
	select {
	case l.queue <- out:
		l.busy++
	default:
		h.logf("collab: Feishu receipt queue full for %s", out.binding.GroupID)
	}
}

func (h *Manager) collabLarkWorker(queue <-chan collabLarkOut) {
	for {
		h.collabLarkRelay(<-queue)
		l := &h.collabLark
		l.mu.Lock()
		l.busy--
		idle := l.busy == 0
		l.mu.Unlock()
		if idle {
			return
		}
	}
}

func (h *Manager) collabLarkIdle() bool {
	l := &h.collabLark
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.busy == 0
}

func (h *Manager) collabLarkRelay(out collabLarkOut) {
	b := out.binding
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	eng, _, _, err := h.collabEngine(ctx)
	if err != nil {
		return
	}
	if out.message != "" {
		m, err := eng.Message(ctx, b.GroupID, out.message)
		if err == nil && collabLarkChair(ctx, eng, b, m) {
			h.collabLarkUpdate(ctx, b, func(x *collabLarkBinding) bool {
				if x.Position >= m.Position {
					return false
				}
				x.Candidate, x.Position = m.ID, m.Position
				return true
			})
		}
		return
	}
	key := ""
	switch out.status {
	case collabLarkStarted:
		key = "hub-collab.lark_opened"
	case collabLarkFeedback:
		key = "hub-collab.lark_feedback"
	case collabLarkFinished:
		id := b.RunID
		if out.followup != "" {
			id = out.followup
		}
		run, err := eng.GetRun(ctx, id)
		if err != nil || run.GroupID != b.GroupID {
			return
		}
		switch run.Status {
		case collabwire.GroupRunStatusConverged:
			key = "hub-collab.lark_finished"
			if out.followup != "" {
				key = "hub-collab.lark_answered"
			}
		case collabwire.GroupRunStatusWaitingDecision:
			key = "hub-collab.lark_decision_needed"
		case collabwire.GroupRunStatusPaused:
			key = "hub-collab.lark_paused"
		case collabwire.GroupRunStatusStopped:
			switch run.StopReason {
			case collabwire.RunStopReasonDispatchDenied:
				key = "hub-collab.lark_denied"
			case collabwire.RunStopReasonDispatchFailed, collabwire.RunStopReasonDispatchInterrupted:
				key = "hub-collab.lark_failed"
			default:
				key = "hub-collab.lark_stopped"
			}
		}
	}
	if key == "" {
		return
	}
	h.collabLarkCommitPost(b, key+string(out.followup), i18n.T(h.userLang(), key), func(x *collabLarkBinding) bool {
		if out.followup != "" {
			if x.FollowupID != out.followup || x.FollowupDone {
				return false
			}
			x.FollowupDone = true
			return true
		}
		if x.Status >= out.status {
			return false
		}
		x.Status = out.status
		return true
	})
}

// Reconcile committed changes missed between engine persistence and the event
// listener. Never repeat an attempted external write or restart an Agent turn.
func (h *Manager) collabLarkRecover(eng collabport.Engine) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	st, err := h.collabLarkLoad(ctx)
	if err != nil || !st.Enabled {
		return
	}
	// Only the snapshot is read under collab.mu at engine startup.
	go h.collabLarkReconcile(eng, st.Bindings)
}

func (h *Manager) collabLarkReconcile(eng collabport.Engine, bindings []collabLarkBinding) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, b := range bindings {
		if b.FollowupID != "" && !b.FollowupDone {
			h.collabLarkQueueOut(collabLarkOut{binding: b, followup: b.FollowupID, status: collabLarkFinished})
		}
		run, err := eng.GetRun(ctx, b.RunID)
		if err != nil || run.GroupID != b.GroupID {
			continue
		}
		status := collabLarkFinished
		switch run.Status {
		case collabwire.GroupRunStatusRunning:
			status = collabLarkStarted
			if run.RoundtablePhase == collabwire.RoundtablePhaseFeedbackWindow {
				status = collabLarkFeedback
			}
		case collabwire.GroupRunStatusQueued:
			// A crash between binding and confirmation must never start work.
			// EndRun also fences off any later run in this same group.
			if current, ok := h.collabLarkBindingFor(b.ChatID, b.RootID, b.Mode); ok && current.ID == b.ID {
				_, _, _ = eng.EndRun(ctx, b.GroupID, b.RunID, collabOwnerID, "")
			}
			continue
		}
		if status > b.Status {
			h.collabLarkQueueOut(collabLarkOut{binding: b, status: status})
		}
		msgs, _, _, _ := eng.ListGroupMessages(ctx, b.GroupID, 0, 0, collabDetailMessages)
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Position > b.Position && collabLarkChair(ctx, eng, b, msgs[i]) {
				h.collabLarkQueueOut(collabLarkOut{binding: b, message: msgs[i].ID})
				break
			}
		}
	}
}
