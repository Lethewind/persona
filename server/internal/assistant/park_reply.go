package assistant

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// Attempts are only a read budget. Recovery and deduplication depend on the saved park and source receipt,
// never this process-local map or an Inbox collection cursor.
type parkReplyBook struct {
	running sync.Mutex
	asked   map[string]time.Time
}

func parkReplyBinding(e *ParkEvidence) bool {
	return e != nil && e.Kind == "person_reply" && e.Contact != nil && schedule.LarkReplyBinding(e.Contact.URL, e.Reply)
}

func parkReplyID(id string) bool { return schedule.LarkReplyID(id) }

// The existing minute source pass owns these reads; no user request/snapshot waits for them and no new
// subscription, feature switch, source write or automatic external message is introduced.
func (s *Service) sweepParkRepliesBounded(now time.Time) {
	b := &s.parkReplies
	if !b.running.TryLock() {
		return
	}
	defer b.running.Unlock()
	s.tasks.turns.judging.RunTimeout(context.Background(), "", 30*time.Second, func(ctx context.Context) {
		if s.ensureTodosLoaded(ctx) != nil {
			return
		}
		tasks := s.todosWhere(ctx, "*", func(t *Todo) bool {
			p := t.Supervision.parking()
			return t.DoneAt == nil && p != nil && p.WaitingOn == parkSomeoneElse && !p.At.IsZero() && parkReplyBinding(p.Evidence)
		})
		if b.asked == nil {
			b.asked = map[string]time.Time{}
		}
		active := make(map[string]bool, len(tasks))
		for _, t := range tasks {
			active[t.ID] = true
		}
		for id := range b.asked {
			if !active[id] {
				delete(b.asked, id)
			}
		}
		slices.SortFunc(tasks, func(a, c Todo) int {
			return cmp.Or(b.asked[a.ID].Compare(b.asked[c.ID]), strings.Compare(a.ID, c.ID))
		})
		for _, t := range tasks[:min(4, len(tasks))] {
			if ctx.Err() != nil {
				return
			}
			if at := b.asked[t.ID]; !at.IsZero() && now.Sub(at) < time.Minute {
				continue
			}
			b.asked[t.ID] = now
			p := t.Supervision.parking()
			cctx, stop := context.WithTimeout(ctx, 8*time.Second)
			var receipt connectorwire.LarkReplyObservation
			err := s.appCall(cctx, AppConnectors, assistantwire.ConnectorsLarkReply, *p.Evidence.Reply, &receipt)
			stop()
			if err == nil {
				err = s.applyParkReply(ctx, t, receipt)
			}
			if err != nil {
				s.tasks.turns.judging.LogErr(err, s.logf, "task %s: read bound person reply: %v", t.ID)
			}
		}
	})
}

func parkReplyMatches(p *TaskReview, o connectorwire.LarkReplyObservation) bool {
	if p == nil || p.WaitingOn != parkSomeoneElse || p.Evidence == nil || p.Evidence.Kind != "person_reply" || p.Evidence.Contact == nil {
		return false
	}
	c := p.Evidence.Contact
	return schedule.LarkReplyMatches(p.At, c.URL, c.Status, c.SentAt, p.Evidence.Reply, p.Reply != nil, o, time.Now())
}

func (s *Service) applyParkReply(ctx context.Context, t Todo, o connectorwire.LarkReplyObservation) error {
	held := t.Supervision.parking()
	if !parkReplyMatches(held, o) {
		return nil
	}
	// Completion/deletion and the ledger transition must not pass each other between the recheck and commit.
	// This is the same todo-write -> supervision-write order used by task updates.
	s.todos.writing.Lock()
	defer s.todos.writing.Unlock()
	v, changed, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		p := v.parking()
		cur, ok := s.todoNow(t.ID)
		if !ok || cur.DoneAt != nil || p == nil || !p.At.Equal(held.At) || !parkReplyMatches(p, o) {
			return false
		}
		receipt := o
		p.Reply = &receipt
		v.State = reviewPending
		return true
	})
	if err != nil {
		return err
	}
	if changed {
		s.signal(superviseSignal{Todo: t.ID, Kind: sigReview, Key: reviewKey(&v), ParkWake: true,
			Detail: fmt.Sprintf("The named person replied in the bound Lark topic: %s (message %s). This is a source reply, not an owner decision or Agent delivery.",
				held.Evidence.Contact.URL, o.Reply.ID)})
	}
	return nil
}

func (v *Supervision) lastParkWakeOn() *schedule.TaskWakeOn {
	if v == nil {
		return nil
	}
	for i := len(v.Reviews) - 1; i >= 0; i-- {
		if r := &v.Reviews[i]; r.Verdict == reviewParked && r.Evidence != nil && r.Evidence.WakeOn != nil {
			return r.Evidence.WakeOn
		}
	}
	return nil
}

func (s *Service) listParkWakeOns(ctx context.Context, emit func(string, time.Time, *schedule.TaskWakeOn)) {
	if s.ensureTodosLoaded(ctx) != nil {
		return
	}
	for _, t := range s.todosWhere(ctx, "*", func(t *Todo) bool {
		p := t.Supervision.parking()
		return t.DoneAt == nil && p != nil && p.WaitingOn == parkSomeoneElse && !p.At.IsZero() &&
			p.Evidence != nil && p.Evidence.WakeOn != nil && p.Evidence.WakeOn.Woke == nil
	}) {
		p := t.Supervision.parking()
		emit(t.ID, p.At, p.Evidence.WakeOn)
	}
}

func (s *Service) applyParkWakeOn(ctx context.Context, todoID string, parkedAt time.Time, read *schedule.TaskWakeOn, woke *schedule.TaskWakeReplies, _ time.Time) {
	if woke == nil || len(woke.IDs) == 0 {
		return
	}
	s.todos.writing.Lock()
	defer s.todos.writing.Unlock()
	var detail string
	v, changed, err := s.updateSupervision(ctx, todoID, func(v *Supervision) bool {
		p := v.parking()
		cur, ok := s.todoNow(todoID)
		if !ok || cur.DoneAt != nil || p == nil || p.WaitingOn != parkSomeoneElse || !p.At.Equal(parkedAt) ||
			p.Evidence == nil || !p.Evidence.WakeOn.SameWait(read) {
			return false
		}
		w := p.Evidence.WakeOn.Clone()
		w.RecordWoke(woke)
		p.Evidence.WakeOn = w
		v.State = reviewPending
		detail = schedule.ParkWakeDetail(w)
		return true
	})
	if err != nil {
		s.logf("task %s: save wake_on reply: %v", todoID, err)
		return
	}
	if changed {
		s.signal(superviseSignal{Todo: todoID, Kind: sigReview, Key: reviewKey(&v), ParkWake: true, Detail: detail})
	}
}
