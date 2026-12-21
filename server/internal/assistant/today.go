package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The "Today" card at the top of the day in an assistant conversation, and the kinds of tasks the user lets start
// without asking (docs/assistant/unified-entry.md "Chat structure", decision 1).

type (
	todayBody    = assistantwire.TodayBody
	todayTask    = assistantwire.TodayTask
	todayMeeting = assistantwire.TodayMeeting
	todayChat    = assistantwire.TodayChat
	todayFailed  = assistantwire.TodayFailed
)

const todayFailedMax = 8

const feedToday = "today" // ref: the user's date; body: todayBody

// ensureToday returns the card for the user's day. A former main's card keeps its original conversation.
func (s *Service) ensureToday(ctx context.Context, conversation string) (FeedItem, bool, error) {
	return s.ensureTodayAt(ctx, conversation, time.Now().In(s.location(ctx)))
}

func (s *Service) ensureTodayAt(ctx context.Context, conversation string, now time.Time) (FeedItem, bool, error) {
	day := dayStart(now)
	date := now.Format("2006-01-02")
	// Let an in-flight read of the previous main finish before checking its feed.
	s.tasks.todayLocks.acquire(date)
	defer s.tasks.todayLocks.release(date)
	conversations := []string{conversation}
	if cfg := s.settings(ctx); cfg.Main == conversation {
		for _, f := range cfg.Former {
			if f.SessionID != "" && f.SessionID != conversation {
				conversations = append(conversations, f.SessionID)
			}
		}
	}
	if item, err := s.findToday(ctx, conversations, date, day); err != nil || item.ID != "" {
		return item, false, err
	}
	body := todayBody{Date: date}
	since := day.Add(-6 * time.Hour) // yesterday from 18:00: what finished overnight
	if done, err := s.feedItems(ctx, conversation, since); err == nil {
		// A task gets a receipt per stretch of work: it is listed once, by its latest one (done, not cut off after).
		var order []string
		latest, at := map[string]receiptBody{}, map[string]time.Time{}
		for _, it := range done {
			if it.Kind != feedReceipt {
				continue
			}
			var rb receiptBody
			if json.Unmarshal(it.Body, &rb) != nil {
				continue
			}
			if _, seen := latest[it.Ref]; !seen {
				order = append(order, it.Ref)
			}
			latest[it.Ref], at[it.Ref] = rb, it.At
		}
		for _, id := range order {
			rb := latest[id]
			if rb.State != "done" {
				continue
			}
			// A done receipt is the end of a stretch of work, not of the task: one still open is not done (#6153).
			// One gone from the list stands on its receipt, its time too (#25119).
			if t, ok, err := s.todo(ctx, id); err == nil && ok && t.DoneAt == nil {
				continue
			} else if err == nil && ok {
				at[id] = *t.DoneAt
			}
			body.Done = append(body.Done, todayTask{ID: wireids.TodoID(id), Title: rb.Title, At: at[id].In(now.Location())})
		}
	}
	if s.ensureTodosLoaded(ctx) == nil {
		mine := s.todosWhere(ctx, conversation, func(t *Todo) bool { return t.Origin == conversation && t.DoneAt == nil })
		slices.SortFunc(mine, func(a, b Todo) int { return a.CreatedAt.Compare(b.CreatedAt) })
		lists := machineSessions{}
		for _, t := range mine {
			if t.Supervision.state(t) == reviewPending {
				body.PendingReview = append(body.PendingReview, todayTask{ID: wireids.TodoID(t.ID), Title: t.Title, At: taskapp.ReviewSince(t.Supervision.PendingSince, t.Supervision.UpdatedAt).In(now.Location())})
				continue
			}
			switch agents := s.taskAgentsIn(ctx, t, lists); taskState(t, agents) {
			case "needs_you", "interrupted":
				body.Waiting = append(body.Waiting, todayTask{ID: wireids.TodoID(t.ID), Title: t.Title, At: taskapp.WaitingSince(agents, now).In(now.Location())})
			case "working", "waiting": // waiting on its background work or a wake-up is still under way (#3274)
				body.Working++
			}
		}
	}
	live := s.connectorSnapshots(ctx) // one ask for the meetings and the chats
	if cal := snapshotCalendar(live, now); cal != nil {
		for _, e := range cal.Events {
			body.Meetings = append(body.Meetings, todayMeeting{Start: e.Start, End: e.End, Title: e.Title})
		}
	}
	if chats := snapshotChats(live); chats != nil {
		for _, c := range chats.AtMe {
			body.AtMe = append(body.AtMe, todayChat{Name: c.Name, Unread: c.Unread, Preview: c.Preview})
		}
		body.Unread = len(chats.Other)
	}
	body.Failed, body.FailedTotal = s.todayFailures(ctx, conversation, since, now.Location())
	it, err := s.appendFeedAt(ctx, conversation, feedToday, date, body, day)
	return it, true, err
}

func (s *Service) findToday(ctx context.Context, conversations []string, date string, day time.Time) (FeedItem, error) {
	if st, ok := s.store().(interface {
		TodayFeed(context.Context, []string, string) (*db.FeedRow, error)
	}); ok {
		row, err := st.TodayFeed(ctx, conversations, date)
		if err != nil || row == nil {
			return FeedItem{}, err
		}
		return FeedItem{ID: row.ID, Conversation: row.Conversation, At: row.At, Kind: row.Kind, Ref: row.Ref, Body: row.Body}, nil
	}
	for _, id := range conversations {
		if s.conversationIDAvailable(ctx, id) != nil {
			continue
		}
		items, err := s.rawFeed(ctx, id, day.Add(-time.Second))
		if err != nil {
			return FeedItem{}, err
		}
		for _, it := range items {
			if it.Kind == feedToday && it.Ref == date {
				return it, nil
			}
		}
	}
	return FeedItem{}, nil
}

func dayStart(now time.Time) time.Time { return feedwindow.DayStart(now) }

// todayFailures is what did not go through since since (#4124), newest first: the conversation's tasks whose agent did
// not start (conversation "*": any conversation's), and the scheduled runs that failed or were skipped. It also returns
// how many there were in all.
func (s *Service) todayFailures(ctx context.Context, conversation string, since time.Time, loc *time.Location) ([]todayFailed, int) {
	var out []todayFailed
	for _, t := range s.todosWhere(ctx, conversation, func(t *Todo) bool { return t.DoneAt != nil && t.StartError != "" && !t.DoneAt.Before(since) }) {
		out = append(out, todayFailed{Kind: assistantwire.TodayFailureKindTask, ID: assistantwire.TodayFailureID(t.ID), Title: t.Title, At: t.DoneAt.In(loc),
			Why: clip(oneLine(t.StartError), 60)})
	}
	if sc, err := s.schedule().LockedSchedule(ctx); err == nil {
		for _, r := range sc.MissedRuns(since) {
			out = append(out, todayFailed{Kind: assistantwire.TodayFailureKindRoutine, ID: assistantwire.TodayFailureID(r.RefID), Ref: r.ID, Title: clip(r.Title, 60),
				At: r.At.In(loc), Why: clip(oneLine(r.Error), 60), Skipped: r.Status == schedule.RunSkipped})
		}
		sc.Mu.Unlock()
	}
	slices.SortStableFunc(out, func(a, b todayFailed) int { return b.At.Compare(a.At) })
	return out[:min(len(out), todayFailedMax)], len(out)
}

// todayFinished is the tasks that were closed since since without a failed start, newest first (conversation "*": any
// conversation's): the finished side of todayFailures, read from the tasks themselves.
func (s *Service) todayFinished(ctx context.Context, conversation string, since time.Time, loc *time.Location) []todayDone {
	var out []todayDone
	for _, t := range s.todosWhere(ctx, conversation, func(t *Todo) bool { return t.DoneAt != nil && t.StartError == "" && !t.DoneAt.Before(since) }) {
		out = append(out, todayDone{ID: t.ID, Title: t.Title, At: t.DoneAt.In(loc)})
	}
	slices.SortStableFunc(out, func(a, b todayDone) int {
		if c := b.At.Compare(a.At); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// todayDone is one task closed in the window todayFinished looks at.
type todayDone struct {
	ID    string
	Title string
	At    time.Time
}

// ---- kinds that start without asking ----

// trustKind is a remembered kind of task (trustKey), as the settings page lists it.
type trustKind struct {
	Key       string `json:"key"`
	Machine   string `json:"machine"`
	Cwd       string `json:"cwd"`
	Readonly  bool   `json:"readonly"`
	Ambiguous bool   `json:"ambiguous,omitempty"`
}

func (s *Service) trustList(ctx context.Context) ([]trustKind, error) {
	have, err := s.trustedKindsErr(ctx)
	if err != nil {
		return nil, err
	}
	out := []trustKind{}
	for k := range have {
		parts := strings.Split(k, "|")
		if len(parts) < 3 {
			continue
		}
		if len(parts) == 3 {
			out = append(out, trustKind{Key: k, Machine: parts[0], Cwd: parts[1], Readonly: parts[2] == "read"})
			continue
		}
		// A legacy machine ID or a directory can contain '|'. Neither side of the separator is recoverable from the
		// key alone. A path-escaped identifier retains the whole key in older clients' lastPathComponent titles;
		// it is not a resolved directory.
		mode := parts[len(parts)-1]
		if mode == "read" || mode == "edit" {
			out = append(out, trustKind{Key: k, Cwd: url.PathEscape(k), Readonly: mode == "read", Ambiguous: true})
		}
	}
	slices.SortFunc(out, func(a, b trustKind) int { return strings.Compare(a.Key, b.Key) })
	return out, nil
}

// forgetTrust stops a kind from starting without asking; false when it was not remembered. A failed read is an
// error, never an empty list written back.
func (s *Service) forgetTrust(ctx context.Context, key string) (bool, error) {
	st := s.store()
	if st == nil {
		return false, errors.New("no store")
	}
	s.tasks.trustMu.Lock()
	defer s.tasks.trustMu.Unlock()
	have, err := s.trustedKindsErr(ctx)
	if err != nil {
		return false, err
	}
	if !have[key] {
		return false, nil
	}
	delete(have, key)
	keys := make([]string, 0, len(have))
	for k := range have {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return true, st.PutSetting(ctx, trustSetting, keys)
}

func (s *Service) todayRoutes() {
	s.handle("POST /api/v1/assistant/conversations/{id}/today", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change conversations"))
			return
		}
		it, made, err := s.ensureToday(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		s.writeConversationJSON(r.Context(), w, it.Conversation, map[string]any{"item": it, "new": made})
	})
	s.handle("GET /api/v1/task-trust", func(w http.ResponseWriter, r *http.Request) {
		kinds, err := s.trustList(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"kinds": kinds})
	})
	s.handle("DELETE /api/v1/task-trust", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change settings"))
			return
		}
		ok, err := s.forgetTrust(r.Context(), r.URL.Query().Get("key"))
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if !ok {
			apierr.Write(w, http.StatusNotFound, errors.New("not remembered"))
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true})
	})
}
