package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/briefingadapt"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/modapi"
)

// New runs require the active installation. Delivery callbacks finish accepted work from the retained snapshot.

type (
	briefFacts = modapi.BriefSnapshot
	briefRun   = modapi.BriefRun
)

func (s *Service) briefTaskInfo(ctx context.Context, t schedule.Task) modapi.BriefTaskInfo {
	label := t.Label()
	fallbackLabel := label
	if s.exitPolicy(ctx, label, t.SessionID, t.Space).Redact {
		fallbackLabel, _ = s.redactedNotice(ctx, s.lang(ctx), t.Space)
	}
	return modapi.BriefTaskInfo{
		ID:            t.ID,
		Label:         label,
		FallbackLabel: fallbackLabel,
		HasDelivery:   t.Delivery != nil,
		Contributions: t.RoutineContributions,
		Facts:         t.Facts,
		Report:        t.Report,
		SessionID:     t.SessionID,
		RunSessionID:  t.RunSessionID,
		MachineID:     t.MachineID,
	}
}

func briefScheduleRun(r schedule.ScheduleRun) modapi.BriefScheduleRun {
	return modapi.BriefScheduleRun{
		ID:        r.ID,
		RefID:     r.RefID,
		SessionID: r.SessionID,
		MachineID: r.MachineID,
		Due:       r.Due,
		Retried:   r.Retried,
		Manual:    r.Manual,
	}
}

func (s *Service) briefSent(run schedule.ScheduleRun) {
	if r := s.retainedBriefingRunner(); r != nil {
		r.Sent(briefScheduleRun(run))
	}
}

func (s *Service) briefOf(session string) *briefRun {
	r := s.retainedBriefingRunner()
	if r == nil {
		return nil
	}
	return r.SessionRun(session)
}

func (s *Service) briefFailure(session, asked string, cut bool) bool {
	r := s.retainedBriefingRunner()
	if r == nil {
		return false
	}
	return r.IsFailure(session, asked, cut)
}

func (s *Service) briefFallback(ctx context.Context, scheduled schedule.ScheduleRun, t schedule.Task, m Device) {
	if r := s.retainedBriefingRunner(); r != nil {
		t = taskWithNoticeOrigin(t, scheduled)
		r.Fallback(ctx, briefScheduleRun(scheduled), s.briefTaskInfo(ctx, t), modapi.BriefDevice{ID: m.ID, Name: m.Name})
	}
}

func (s *Service) briefNotStarted(ctx context.Context, t schedule.Task, failed schedule.ScheduleRun, retry bool) {
	if r := s.retainedBriefingRunner(); r != nil {
		t = taskWithNoticeOrigin(t, failed)
		r.NotStarted(ctx, s.briefTaskInfo(ctx, t), briefScheduleRun(failed), retry)
	}
}

// taskWithNoticeOrigin restores the source conversation captured before runTask changed its destination. Briefing
// fallbacks need it for the same Space/session redaction decision as failure routing.
func taskWithNoticeOrigin(t schedule.Task, run schedule.ScheduleRun) schedule.Task {
	if run.NoticeOriginSet {
		t.MachineID, t.SessionID = run.NoticeOrigin.MachineID, run.NoticeOrigin.SessionID
	}
	return t
}

func (s *Service) briefReached(session string) {
	if r := s.retainedBriefingRunner(); r != nil {
		r.Reached(session)
	}
}

func (s *Service) briefingGrace(ctx context.Context, local time.Time, start int) int {
	r, ok := s.briefingRunner(ctx)
	if !ok {
		return 0
	}
	return r.Grace(ctx, local, start)
}

// briefMirror sends the cards of a routine with facts in place of its answer's cards (feishuMirror): the model's answer
// on top, the facts under it. Required owner waits continue onto more cards rather than crossing Feishu's physical
// budget. The push port's per-index key makes every continuation retry independently and idempotently.
func (s *Service) briefMirror(ctx context.Context, machine, session, label string, run *briefRun, receipt, answer, turn string, delivery *schedule.TaskDelivery) {
	openLabel, openURL := s.openLink(ctx, machine, session)
	cards, _, shown := s.scheduleCards(run.Facts, run.Label, answer, "", openLabel, openURL)
	if len(cards) == 0 {
		return
	}
	sum := sha256.Sum256([]byte("brief\x00" + machine + "\x00" + session + "\x00" + turn + "\x00" + answer))
	to := s.larkMirror(machine, session, label, false, answer, turn, delivery)
	s.retainedBriefingRunner().PostMirror(ctx, to, run.Facts.Lang, cards, "b"+hex.EncodeToString(sum[:8]), receipt,
		func() { s.briefAsked(run.Facts, shown) })
}

func (s *Service) scheduleCards(f *briefFacts, label, answer, header, openLabel, openURL string) ([]modapi.BriefCardPage, string, []string) {
	r := s.retainedBriefingRunner()
	if r == nil {
		return nil, "", nil
	}
	return r.RenderCards(f, label, answer, header, openLabel, openURL)
}

func (s *Service) retainedBriefingRunner() *briefingadapt.Runner {
	return s.backgroundComponents.briefing
}

// briefAsked notes that the briefing card with the Accept buttons of the tasks shown went out: those tasks are not
// reminded that day (remindAcceptance), the card asked for them. Only the round the card was made for counts.
func (s *Service) briefAsked(f *briefFacts, shown []string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second) // not the mirror's: this may run on its retry
	defer cancel()
	s.setupTold(fromBriefSetup(f.Setup), f.At) // the card carried the week's block
	asked := map[string]time.Time{}
	for _, r := range f.Accept {
		asked[r.ID] = r.Asked
	}
	b := &s.accept
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.loadAcceptLocked(ctx) {
		return
	}
	for _, id := range shown {
		if a := b.asks[id]; a != nil && a.AskedAt.Equal(asked[id]) {
			a.RemindedAt = time.Now().UTC()
			a.ForBriefing = false // one that waited for a briefing is put to the owner on this card (decision_wait.go)
		}
	}
	s.saveAcceptLocked(ctx)
}

// presentBriefAcceptance annotates the response copy of the run's snapshot. Keep unknown
// sections and row fields intact so that a rolling upgrade can read a newer writer's card.
func (s *Service) presentBriefAcceptance(ctx context.Context, it FeedItem) FeedItem {
	var body map[string]json.RawMessage
	var rows []json.RawMessage
	if json.Unmarshal(it.Body, &body) != nil || json.Unmarshal(body["accept"], &rows) != nil {
		return it
	}
	policy := s.settings(ctx).OrchestrationPolicy
	changed := false
	for i, raw := range rows {
		var row struct {
			ID      string    `json:"id"`
			AskedAt time.Time `json:"asked_at"`
		}
		if json.Unmarshal(raw, &row) != nil || row.ID == "" || row.AskedAt.IsZero() {
			continue
		}
		a, readable, hasAsk := s.askCopyReadable(row.ID)
		if !readable {
			break
		}
		if hasAsk && a.AskedAt.Equal(row.AskedAt) {
			todo, found, err := s.todo(ctx, row.ID)
			if err != nil {
				continue
			}
			if found && (ownerPassPending(&a, todo) || a.AcceptedAt.IsZero() && acceptRoundWaits(&a, todo, false, policy)) {
				continue
			}
		}
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &fields)
		fields["handled"] = json.RawMessage("true")
		rows[i], _ = json.Marshal(fields)
		changed = true
	}
	if changed {
		body["accept"], _ = json.Marshal(rows)
		it.Body, _ = json.Marshal(body)
	}
	return it
}
